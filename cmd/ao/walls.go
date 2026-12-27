package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/basecache"
	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/egress"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/skills"
	"agent_orchestrator/web/core"
)

// refuseUnwalled: there is one launcher, the walled one (design 6.2, 6.3; engine review F2). AO_WALLS=1 from older env files is accepted and means nothing; any other value is a
// box that was configured for a launcher this build does not have, and serve says so instead of starting.
func refuseUnwalled() error {
	if v := os.Getenv("AO_WALLS"); v != "" && v != "1" {
		return fmt.Errorf("AO_WALLS=%q: this build has no launcher without walls; unset it (or set 1)", v)
	}
	return nil
}

// newWalls builds the walled launcher from the environment (addresses and directories, no secret) and the database (limits and egress lists are the env version's: they are edited in
// the GUI, rule 6). Settings: egress_never_hosts is the list of hosts no run may ever reach.
func newWalls(pool *pgxpool.Pool, runDir, instance string) *launcher.Walls {
	first, _ := strconv.Atoi(envOr("AO_NET_FIRST", "1"))
	last, _ := strconv.Atoi(envOr("AO_NET_LAST", "250"))
	rd := &render.Renderer{Pool: pool, Files: artifactsDir(), ImportWait: 15 * time.Second}
	opener := &broker.Opener{Pool: pool, Admin: envOr("AO_ADMIN_SOCK", "/srv/ao_app/run/admin/broker.sock")}
	w := &launcher.Walls{
		Step: launcher.Step{Podman: os.Getenv("PODMAN"), RunDir: runDir, Instance: instance, Render: rd.Render},
		Net: launcher.NetConfig{Base: envOr("AO_NET_BASE", "10.90"), First: first, Last: last, Squid: envOr("AO_SQUID", "ao-squid"),
			ListsDir: envOr("AO_LISTS", "/srv/ao_app/squid/lists")},
		SocketRoot:  envOr("AO_SOCKET_ROOT", "/srv/ao_app/run"),
		SecretsRoot: secretsRoot(),
		Broker:      opener,
		Recall:      opener.Recall,
		Limits:      func(sp contract.WakeSpec) launcher.Limits { return limitsOf(pool, sp.RunKey) },
		Seccomp:     envOr("AO_SECCOMP_BROWSER", "/srv/ao_app/seccomp/browser.json"),
		Browser:     func(sp contract.WakeSpec) bool { return browserEnv(pool, sp.RunKey) },
		Hosts:       func(ctx context.Context, sp contract.WakeSpec) ([]string, error) { return hostsOf(ctx, pool, sp) },
		Open:        func(ctx context.Context, sp contract.WakeSpec) (bool, error) { return openEgress(ctx, pool, sp) },
		Never:       func(ctx context.Context) ([]string, error) { return neverHosts(ctx, pool) },
	}
	w.Network, w.NetworkGone = recordNetwork(pool), networkGone(pool)
	if st := skillStore(); st != nil {
		w.Skills, w.TakeBack = skillMounts(pool, st, runDir), takeBack(st, runDir)
	}
	w.Gave = recordGiven(pool)
	w.Prepared = diskRecord(&w.Step)
	w.Base = func(ctx context.Context, sp contract.WakeSpec) (*launcher.Base, error) {
		return basecache.Choose(ctx, pool, runDir, sp.RunKey, sp.Image)
	}
	gs := gitStore()
	w.Look = (&looker{pool: pool, gs: gs, life: lookLife, releases: releaseDir, revision: revision, wait: lookWait}).look
	if gs != nil {
		gs.Remote = gitRemote(pool) // a code connector's project: its repository is on the code host (gitremote.go)
		rd.CardBranch = func(project, cardKey string) string {
			if _, ok := gs.Repo(project); !ok {
				return ""
			}
			return gitsync.Branch(cardKey)
		}
		w.Work, w.WorkBack = workOf(gs), workBack(pool, gs, &w.Step, w.Broker.(*broker.Opener))
	}
	op := w.Broker.(*broker.Opener)
	w.Record = func(ctx context.Context, sp contract.WakeSpec) error { return recordChange(ctx, pool, gs, op, sp) } // once the grant is open: the broker cleans the file list
	return w
}

// secretsRoot is the tmpfs directory of the runs' tool credentials: AO_SECRETS_ROOT, else ao-secrets in this user's runtime directory (a tmpfs that rootless podman needs anyway). Neither:
// "", and a run whose env gives a tool credential is refused in words.
func secretsRoot() string {
	if v := os.Getenv("AO_SECRETS_ROOT"); v != "" {
		return v
	}
	if x := os.Getenv("XDG_RUNTIME_DIR"); x != "" {
		return filepath.Join(x, "ao-secrets")
	}
	return ""
}

// skillStore is the skills repository of this box (skills.FromEnv); nil: no skills are mounted.
func skillStore() *skills.Store { return skills.FromEnv() }

// takeBack reads a finished run's /skills-new clone back into the repository, through the git helper container.
func takeBack(st *skills.Store, runDir string) func(context.Context, string) error {
	return func(ctx context.Context, name string) error {
		d := filepath.Join(runDir, name, "skills-new")
		if _, err := os.Stat(filepath.Join(d, ".git")); err != nil {
			return nil
		}
		_, err := st.Takeback(ctx, d)
		return err
	}
}

func limitsOf(pool *pgxpool.Pool, runKey string) launcher.Limits {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l := launcher.DefaultLimits
	var mem, cpus string
	var pids int
	var shm *string
	if pool.QueryRow(ctx, `SELECT ev.memory, ev.cpus::text, ev.pids, ev.shm FROM ao.runs r JOIN ao.env_versions ev ON ev.id=r.env_version_id WHERE r.run_key=$1`, runKey).Scan(&mem, &cpus, &pids, &shm) == nil {
		l.Memory, l.CPUs, l.Pids = mem, cpus, pids
		if shm != nil {
			l.Shm = *shm
		}
	}
	return l
}

// hostsOf is the run's egress list (design 6.3, M3 §4.5 Q1): the env version's hosts whose allowed_in covers the run's mode, then the hosts of the run's own provider, unless the broker holds its key and calls the provider itself (grant provider.proxied)
// (ready.ProviderHosts: what its module needs, recorded when it was added; for a row from before 0728 its base URL's host). The rule is ready.EgressHosts, which the host check
// also asks; the wall holds every host of the list to the never list (launcher.CheckHosts). The provider is the run's (runs.provider_id), as readiness reads it.
func hostsOf(ctx context.Context, pool *pgxpool.Pool, sp contract.WakeSpec) ([]string, error) {
	var raw []byte
	var recorded []string
	var baseURL string
	var grant []byte
	if err := pool.QueryRow(ctx, `SELECT ev.egress, pr.egress_hosts, pr.base_url, r.grant_json FROM ao.runs r JOIN ao.env_versions ev ON ev.id=r.env_version_id JOIN ao.providers pr ON pr.id=r.provider_id WHERE r.run_key=$1`,
		sp.RunKey).Scan(&raw, &recorded, &baseURL, &grant); err != nil {
		return nil, err
	}
	hosts := ready.ProviderHosts(recorded, baseURL)
	var g struct {
		Provider struct {
			Proxied bool `json:"proxied"`
		} `json:"provider"`
	}
	if json.Unmarshal(grant, &g) == nil && g.Provider.Proxied { // the broker holds this run's key and calls the provider itself (slice 9C): the run reaches the provider through the broker only
		hosts = nil
	}
	return ready.EgressHosts(raw, sp.Mode, hosts)
}

// openEgress decides, once and from the grant the broker stored for this run, whether the run has open egress, and records the decision on the run row (runs.open_egress) BEFORE the list opens:
// the holds of the broker and the deputy-owner's tools key on that one column. The agent version's own switch open_web must be on (a setting of the agent on the Agents page: the owner's
// alone to set), and then both of these must hold:
//   - the run can be let out: it is attended (a chat turn a person typed), or it can change nothing (mode ro and its agent set to no tool servers: the researcher, started by the deputy-owner,
//     typed by nobody). A scheduled run of an agent that has tools stays walled, whatever its switch says.
//   - its stored grant puts no secret into the container: the subscription token as environment (an API or bearer key stays with the broker) or a tool credential as a file, because the agent
//     can read what its container holds and send it out. The one exception is the token of an agent whose owner accepted the exposure (accept_token_exposure), and only in a run that can
//     change nothing (mode ro, the agent set to no tool servers): the 9A rule keeps the token out of every open run that can write, the deputy-owner's above all. A credential file is never
//     accepted.
//
// A run that is let out but holds a secret keeps its normal list, acts as a chat does, and the thread says why once. A typed turn of a session about a project is never let out
// (PAR-110): it gets runs.writes_held instead, so its writes stay the owner's click as they would with open web.
func openEgress(ctx context.Context, pool *pgxpool.Pool, sp contract.WakeSpec) (bool, error) {
	var attended, web, exposure, noTools bool
	var mode string
	var chat *int64
	var raw []byte
	var runID int64
	if err := pool.QueryRow(ctx, `SELECT r.id, r.attended, r.mode, r.chat_id, r.grant_json, av.open_web, av.accept_token_exposure, av.no_tool_servers
		FROM ao.runs r JOIN ao.agent_versions av ON av.id=r.agent_version_id WHERE r.run_key=$1`, sp.RunKey).Scan(&runID, &attended, &mode, &chat, &raw, &web, &exposure, &noTools); err != nil {
		return false, err
	}
	if !web || !(attended || (mode == "ro" && noTools)) {
		return false, nil
	}
	var g broker.Grant
	if raw == nil || json.Unmarshal(raw, &g) != nil { // no stored grant yet: nothing is known about the container, so nothing opens
		return false, nil
	}
	if g.HoldsCredentialFiles() || (g.HoldsToken() && !(exposure && noTools && mode == "ro")) {
		if chat != nil {
			pool.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, run_id, created_by) SELECT ch.id, 'system', $2, $3, ch.agent_id FROM ao.chats ch WHERE ch.id=$1
				AND NOT EXISTS (SELECT 1 FROM ao.messages m WHERE m.run_id=$3 AND m.role='system' AND m.reply_to IS NULL)`, *chat, openOffWords, runID)
		}
		return false, nil
	}
	// here the run would be let out: a session about a project is not, and records the hold that open web would have put on its writes
	if attended && chat != nil {
		tag, err := pool.Exec(ctx, `UPDATE ao.runs SET writes_held=true WHERE id=$1 AND EXISTS (SELECT 1 FROM ao.chats WHERE id=$2 AND project_id IS NOT NULL)`, runID, *chat)
		if err != nil || tag.RowsAffected() > 0 {
			return false, err
		}
	}
	if sp.Look != nil && sp.Look.Project != "" { // a project's code is mounted: it never meets the open web, whatever the switches say
		return false, nil
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET open_egress=true WHERE id=$1`, runID); err != nil {
		return false, err
	}
	return true, nil
}

// openOffWords is the one line the thread gets when a run's open web access is off for the reason above.
const openOffWords = "Open web access is off for this turn: a key would be inside the container, where the agent could read it and send it out. It reaches only its own allowlist."

// neverHosts is the list of hosts no run may reach, whatever an env says (the real site). The row is seeded and the owner edits it in Settings (Limits, the Never list box); a missing row is
// an error and not an empty list (ready.NeverHosts), because an unreadable never list must stop a start and not quietly lift the wall.
func neverHosts(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	return ready.NeverHosts(ctx, pool)
}

// neverList is the never-list rule for the Tool servers service (pkg/service/integrations NeverList): ready.NeverHosts and ready.NeverHit, the rule every run is held to.
type neverList struct{ pool *pgxpool.Pool }

func (n neverList) NeverHit(ctx context.Context, host string) (string, bool, error) {
	never, err := ready.NeverHosts(ctx, n.pool)
	if err != nil {
		return "", false, err
	}
	hit, bad := ready.NeverHit(host, never)
	return hit, bad, nil
}

// gitStore is the projects' repositories of this box (AO_GIT_DIR holds <project>.git; AO_GITSYNC_SCRIPT is ops/git/gitsync.sh as deployed). Without a directory no project keeps its work in git.
func gitStore() *gitsync.Store {
	dir := os.Getenv("AO_GIT_DIR")
	if dir == "" {
		return nil
	}
	return &gitsync.Store{Script: envOr("AO_GITSYNC_SCRIPT", "/srv/ao_app/bin/gitsync.sh"), Dir: dir, Image: envOr("AO_GIT_IMAGE", "localhost/ao-tools-build:1")}
}

// workBack takes what a finished rw run committed on its card's branch back into the project's repository (design 9.4). A read-only run wrote nothing; a project with no repository has scratch work.
func workBack(pool *pgxpool.Pool, gs *gitsync.Store, step *launcher.Step, clean core.Redactor) func(context.Context, string) error {
	return func(ctx context.Context, name string) error {
		var slug, key, uid, agent, mode, runKey string
		var full bool // ended for filling the disk (pkg/diskguard): it could not tidy up
		if err := pool.QueryRow(ctx, `SELECT p.slug, p.prefix||'-'||c.no, c.uid::text, a.name, r.mode, r.run_key, coalesce(r.limit_hit->>'disk' = 'true', false) FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id JOIN ao.projects p ON p.id=c.project_id JOIN ao.agents a ON a.id=r.agent_id
			WHERE r.container_name=$1`, name).Scan(&slug, &key, &uid, &agent, &mode, &runKey, &full); errors.Is(err, pgx.ErrNoRows) || (err == nil && mode != "rw") {
			return nil
		} else if err != nil {
			return fmt.Errorf("the run behind container %s cannot be read, so its work cannot be taken back: %w", name, err)
		}
		work := filepath.Join(step.Workspace(contract.WakeSpec{CardUID: uid, Agent: agent}), "work")
		var left string
		var err error
		if full {
			left, err = gs.TakeBackCommitted(ctx, slug, key, work)
		} else {
			err = gs.TakeBack(ctx, slug, key, work)
		}
		if err != nil {
			return err
		}
		if err := recordChangeAfter(ctx, pool, gs, clean, runKey, slug, key); err != nil { // what the run changed, read from the repository: the gate judges the card by it
			return err
		}
		if left != "" {
			return &gitsync.AgentWorkError{Words: left} // not all of it is in the repository: the workspace is kept
		}
		return nil
	}
}

// recordNetwork records the network the run holds from now on (ao.run_networks): the proxy's log names a run only by its client address, and octets are reused (pkg/egress reads
// (octet, net_from..net_to)). Prepare repeats: the open row of the same network stays as it is. A run prepared on another network (its first was removed and made again) gets a new
// row; an open row of its other network is closed now. A spec with no run row (a probe) records nothing. An image build's network (named by its unit, project_image_builds.unit) is
// recorded the same way against the build (migration 0681).
func recordNetwork(pool *pgxpool.Pool) func(context.Context, contract.WakeSpec, int, string) error {
	return func(ctx context.Context, sp contract.WakeSpec, oct int, net string) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE ao.run_networks n SET net_to=now() FROM ao.runs r WHERE r.id=n.run_id AND r.run_key=$1 AND n.net_to IS NULL AND (n.octet<>$2 OR n.network<>$3)`,
				sp.RunKey, oct, net); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO ao.run_networks(run_id, octet, network) SELECT id, $2, $3 FROM ao.runs WHERE run_key=$1
				ON CONFLICT (run_id, octet, network) WHERE net_to IS NULL DO NOTHING`, sp.RunKey, oct, net); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE ao.run_networks n SET net_to=now() FROM ao.project_image_builds b WHERE b.id=n.build_id AND b.unit=$1 AND n.net_to IS NULL AND (n.octet<>$2 OR n.network<>$3)`,
				sp.RunKey, oct, net); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO ao.run_networks(build_id, octet, network) SELECT id, $2, $3 FROM ao.project_image_builds WHERE unit=$1
				ON CONFLICT (build_id, octet, network) WHERE net_to IS NULL AND build_id IS NOT NULL DO NOTHING`, sp.RunKey, oct, net)
			return err
		})
	}
}

// networkGone closes the run's open windows when its network is gone (removed by the run's removal or the janitor's sweep, or found gone). A failed write is logged: the window stays
// open, the run page says "end not recorded", and the next run on the octet overtakes it (pkg/egress Attribute).
func networkGone(pool *pgxpool.Pool) func(context.Context, string) {
	return func(ctx context.Context, name string) {
		if _, err := pool.Exec(ctx, `UPDATE ao.run_networks n SET net_to=now() WHERE n.net_to IS NULL AND (
			n.run_id IN (SELECT id FROM ao.runs WHERE container_name=$1) OR n.build_id IN (SELECT id FROM ao.project_image_builds WHERE unit=$1))`, name); err != nil {
			log.Printf("walls: the end of the network of %s is not recorded: %v", name, err)
		}
	}
}

// browserEnv says whether the run's environment holds a browser, or its agent is set to the browser sandbox profile (the researcher drives Chromium itself): such a run is started under the browser's seccomp profile.
func browserEnv(pool *pgxpool.Pool, runKey string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var b bool
	return pool.QueryRow(ctx, `SELECT ev.browser OR av.browser FROM ao.runs r JOIN ao.env_versions ev ON ev.id=r.env_version_id JOIN ao.agent_versions av ON av.id=r.agent_version_id WHERE r.run_key=$1`, runKey).Scan(&b) == nil && b
}

// proxyLogOf is the egress proxy whose log becomes each run's hosts and refusals (pkg/egress) and the status page's reading (core.Env.Squid): the walls' own proxy, one name resolved
// once in newWalls (AO_SQUID, default ao-squid). There is no launcher without walls (refuseUnwalled), so walls on means a proxy is configured; no walls: none, and no collector.
func proxyLogOf(pool *pgxpool.Pool, w *launcher.Walls) (string, *egress.Collector) {
	if w == nil {
		return "", nil
	}
	return w.Net.Squid, &egress.Collector{DB: pool, Pod: w.Pod, Squid: w.Net.Squid, Base: w.Net.Base}
}
