// Package render builds what an agent is given for one run (design 9.1, 8.1): /config/role.json and role.md, /inbox/ready.md, history.md and the wake message. Every part comes from the
// database (the GUI's values, rule 6); the code adds only event facts, never how-to text. The launcher writes the files; nothing here touches the disk.
package render

import (
	"agent_orchestrator/pkg/proof"
	"agent_orchestrator/pkg/visitor"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/store"
)

// LocalPort is the loopback port sockfwd listens on inside a run (role.json local_port).
const LocalPort = 8900

// sessionLine is what every chat turn a person typed is told, first or resumed: the words its user's screen has for it.
const sessionLine = "You are talking with a person on the app's Chat page. Call this conversation a session, as the page does, and do not explain containers, folders or how you are run unless asked."

// resumedLine tells a resumed run which kind of wake it is and where to look (rule 2 of the common rules).
const resumedLine = "This is a resumed wake: read only /inbox/delta.md (what changed since your last run); do not re-read ready.md or recall, unless you lost the text of one or do not remember your earlier run on this card: then orient as on a first wake."

// RoleMax is the largest role.md the harnesses can pass on a command line (one argument is limited to 128 KB by the kernel): a bigger one is a configuration problem in words.
const RoleMax = 100 << 10

// Renderer reads the run's row and what hangs from it.
type Renderer struct {
	Pool *pgxpool.Pool
	// CardBranch gives the branch of a card (by project slug and card key) when the project keeps its work in git, empty when it does not; nil: no project does. An rw run of such a project is told to commit on that branch (ready.md). The caller owns the branch rule (gitsync.Branch).
	CardBranch func(project, cardKey string) string
	// Files is the store of evidence files (agentfs.Importer.Files), read to put a report into an inbox.
	Files string
	// ImportWait is how long a render waits for report files that are attached but not stored yet.
	ImportWait time.Duration
}

// usesSubagentModel: which harnesses give their subagents a model of their own. The harness manifest has no capability list yet (the harness name is all the data there is), so this is the ONE place
// that names it; the other harnesses ignore the field (the editor says so).
func usesSubagentModel(harness string) bool { return harness == "claude" }

type run struct {
	ID                                   int64
	Slug, Goals, Key, Title, Body, Scope string
	Node, Stage, Mode, AgentName         string
	AgentMD, CommonMD, ProjectMD         string
	AgentSHA, CommonSHA, ProjectSHA      string
	Effort, Harness, Model, Subagent     string
	MaxTurns                             *int // nil: no turn cap
	Context, MaxOut                      *int // the model row's values; nil: not known
	Vision                               bool
	Wire, BaseURL, Auth, Provider        string
	CardID                               int64
	Kind                                 string // ao.runs.kind: step, gate_review, consult, chat, check
	Attended                             bool   // ao.runs.attended: a chat turn a person typed
	WFV                                  *int64
	GrantRaw                             []byte
	SkillCommits                         map[string]string // by skill source: the commit the run was given (runs.skill_commits; local's also in skills_commit)
	SkillNames                           []string
	SkillWrite                           bool
	RecallStatus, RecallMD               string
}

func (r *Renderer) load(ctx context.Context, runKey string) (*run, error) {
	var x run
	var wfv *int64
	var local string
	var commits []byte
	err := r.Pool.QueryRow(ctx, `SELECT r.id, coalesce(p.slug,''), coalesce(gv.body_md, p.goals, ''), coalesce(p.prefix||'-'||c.no,''), coalesce(c.title,''), coalesce(c.body_md,''), coalesce(c.scope_md,''),
			coalesce(r.node_id,''), coalesce(r.stage_key,''), r.mode, a.name, av.instructions_md, av.instructions_sha, coalesce(cv.body_md,''), coalesce(cv.sha,''), coalesce(pv.body_md,''), coalesce(pv.sha,''),
			r.effort, h.name, r.model, coalesce(av.subagent_model,''), av.max_turns, pm.context_tokens, pm.max_output_tokens, pm.vision, pr.wire, pr.base_url, pr.auth, pr.name, coalesce(c.id,0), r.workflow_version_id,
			coalesce(r.grant_json,'{}'::jsonb), coalesce(r.skills_commit,''), coalesce(r.skill_commits,'{}'::jsonb), av.skill_write, coalesce(r.recall_status,''), coalesce(r.recall_md,''), r.kind, r.attended
		FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id JOIN ao.agent_versions av ON av.id=r.agent_version_id JOIN ao.harness_versions h ON h.id=r.harness_version_id
		JOIN ao.providers pr ON pr.id=r.provider_id JOIN ao.provider_models pm ON pm.provider_id=r.provider_id AND pm.model=r.model
		LEFT JOIN ao.projects p ON p.id=r.project_id LEFT JOIN ao.cards c ON c.id=r.card_id
		LEFT JOIN ao.goals_versions gv ON gv.id=r.goals_version_id LEFT JOIN ao.instruction_versions cv ON cv.id=r.common_version_id LEFT JOIN ao.instruction_versions pv ON pv.id=r.project_instr_ver_id
		WHERE r.run_key=$1`, runKey).Scan(&x.ID, &x.Slug, &x.Goals, &x.Key, &x.Title, &x.Body, &x.Scope, &x.Node, &x.Stage, &x.Mode, &x.AgentName, &x.AgentMD, &x.AgentSHA, &x.CommonMD, &x.CommonSHA,
		&x.ProjectMD, &x.ProjectSHA, &x.Effort, &x.Harness, &x.Model, &x.Subagent, &x.MaxTurns, &x.Context, &x.MaxOut, &x.Vision, &x.Wire, &x.BaseURL, &x.Auth, &x.Provider, &x.CardID, &wfv,
		&x.GrantRaw, &local, &commits, &x.SkillWrite, &x.RecallStatus, &x.RecallMD, &x.Kind, &x.Attended)
	x.WFV = wfv
	if err != nil {
		return &x, err
	}
	if x.SkillCommits, err = skillCommits(local, commits); err != nil {
		return &x, fmt.Errorf("render: run %s: %w", runKey, err)
	}
	return &x, r.loadSkills(ctx, &x)
}

// loadSkills reads the run's skills from the plan its grant recorded (runs.plan, design v3 M4 3.3), the agent's role skills then the environment's, and never from the agent or project
// rows again: an edit after the grant changes neither what the run is told nor what it is given.
func (r *Renderer) loadSkills(ctx context.Context, x *run) error {
	plan, _, ok, err := store.RecordedPlan(ctx, r.Pool, x.ID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("run %d has no recorded plan: its grant records one when it opens, before the render (the grant was not opened)", x.ID)
	}
	for _, k := range plan.Skills {
		x.SkillNames = append(x.SkillNames, k.Name)
	}
	return nil
}

func sha(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// Render returns the run's files by path under the run's directory (config/role.json, config/role.md, inbox/ready.md, inbox/history.md, inbox/msg.json, and inbox/delta.md on a resumed wake) and records the hashes of
// its parts on the run row. Safe to call again for the same run.
func (r *Renderer) Render(ctx context.Context, sp contract.WakeSpec) (map[string][]byte, error) {
	x, err := r.load(ctx, sp.RunKey)
	if err != nil {
		return nil, fmt.Errorf("render %s: %w", sp.RunKey, err)
	}
	roleMD := roleText(x)
	if len(roleMD) > RoleMax {
		return nil, &ready.ProblemError{Problem: ready.Problem{Code: "role_too_big", Class: ready.Configuration, Text: fmt.Sprintf("The instructions of this run (goals, common rules, agent, project) are %d KB; the limit is %d KB. Shorten them in Setup, then Re-run.", len(roleMD)>>10, RoleMax>>10)}}
	}
	grant, servers, files, mounts := grantOf(x.GrantRaw)
	hashes := map[string]string{"goals": sha(x.Goals), "common": x.CommonSHA, "agent": x.AgentSHA, "project": x.ProjectSHA, "role_md": sha(roleMD)}
	hj, _ := json.Marshal(hashes)
	if _, err := r.Pool.Exec(ctx, `UPDATE ao.runs SET role_hashes=$2 WHERE run_key=$1`, sp.RunKey, hj); err != nil {
		return nil, err
	}
	var prev *prevRun // set on a resumed wake (verb deliver, the harness resumes its own session): the run is given the delta, not the full orientation again
	if sp.Verb == "deliver" {
		if prev, err = r.previousRun(ctx, x); err != nil {
			return nil, err
		}
	}
	readyMD, err := r.readyText(ctx, x, servers, grant.FactoryTools, mounts, files, prev != nil, sp)
	if err != nil {
		return nil, err
	}
	inbox, err := r.cardFiles(ctx, x, prev)
	if err != nil {
		return nil, err
	}
	mcp := []map[string]any{}
	for _, n := range append(append([]string{}, servers...), factoryName(grant.FactoryTools)...) {
		mcp = append(mcp, map[string]any{"name": n, "url": fmt.Sprintf("http://127.0.0.1:%d/mcp/%s", LocalPort, n)})
	}
	stdio, probes, err := r.stdioServers(ctx, x.ID)
	if err != nil {
		return nil, err
	}
	mcp = append(mcp, stdio...)
	baseURL := x.BaseURL
	if grant.Provider.Proxied { // the key stays with the broker: the harness calls the broker's model route on its own socket (modelproxy.go)
		baseURL = fmt.Sprintf("http://127.0.0.1:%d%s", LocalPort, contract.ModelRoute)
	}
	roleMap := map[string]any{"harness": x.Harness, "project": x.Slug, "card": x.Key, "card_uid": sp.CardUID, "agent": x.AgentName, "run": x.ID, "mode": x.Mode,
		"wire": x.Wire, "auth": x.Auth, "model": x.Model, "effort": x.Effort, "base_url": baseURL, "local_port": LocalPort, "images": x.Vision, "mcp": mcp, "probes": probes, "tools_enabled": true, "role_hashes": hashes}
	resolved := map[string]string{"main": x.Model}
	if x.Subagent != "" && usesSubagentModel(x.Harness) { // absent = today's role.json exactly; a harness that ignores it is not told, and the run does not claim it
		roleMap["subagent_model"] = x.Subagent
		resolved["subagent"] = x.Subagent
	}
	if x.Context != nil { // what the model row says; absent = unknown, and the harness uses its own default
		roleMap["context_tokens"] = *x.Context
	}
	if x.MaxOut != nil {
		roleMap["max_output_tokens"] = *x.MaxOut
	}
	if x.MaxTurns != nil { // a turn cap only when the agent has one set; no key, no cap
		roleMap["max_turns"] = *x.MaxTurns
	}
	limit, err := store.ToolCallLimit(ctx, r.Pool)
	if err != nil {
		return nil, err
	}
	// a minute longer than the broker's own limit, so the broker is the one that gives up and records it
	roleMap["tool_timeout_seconds"] = int((limit + time.Minute).Seconds())
	role, _ := json.Marshal(roleMap)
	rm, _ := json.Marshal(resolved)
	if _, err := r.Pool.Exec(ctx, `UPDATE ao.runs SET resolved_models=$2 WHERE id=$1`, x.ID, rm); err != nil {
		return nil, err
	}
	note, pictures, err := attachmentFiles(sp, x.Vision, x.Model)
	if err != nil {
		return nil, err
	}
	text, err := r.message(ctx, x, sp, prev != nil, note)
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{"config/role.json": role, "config/role.md": []byte(roleMD), "inbox/ready.md": []byte(readyMD)}
	maps.Copy(out, lookDelta(inbox, x, sp))
	for rel, b := range pictures {
		out[rel] = b
	}
	// The wake message (the file the harness is given as its argument): card, project and status of a card run (empty with no card), kind = the run's ao.runs.kind (a harness answers a chat
	// turn with the owner's text as it is: harness/lib/common.sh wake_prompt), and text, what the agent is told.
	out["inbox/msg.json"], _ = json.Marshal(map[string]string{"card": x.Key, "project": x.Slug, "status": x.Stage, "kind": x.Kind, "text": text})
	return out, nil
}

// stdioServers are the servers of the run that start INSIDE its environment (a browser's MCP): the stdio servers of the plan its grant recorded (runs.plan, design v3 M4 §3.3: its
// environment's list and its node's slots) that the environment's image carries (env_versions.tools, set from the image's own label). The render reads the recorded plan and never
// computes it again, so an edit after the grant changes neither what the run is told nor what it starts. The harness starts each by its command; the probes are run once by the
// readiness check to prove each can start. A server the image does not carry is left out, not started to fail: the run is told what it has (ready.md), and nothing else.
func (r *Renderer) stdioServers(ctx context.Context, runID int64) (servers []map[string]any, probes [][]string, err error) {
	plan, _, ok, err := store.RecordedPlan(ctx, r.Pool, runID)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, fmt.Errorf("run %d has no recorded plan: its grant records one when it opens, before the render (the grant was not opened)", runID)
	}
	for _, t := range plan.Tools {
		if t.Kind != environment.KindStdio || !t.Carried {
			continue
		}
		var cmd, probe []string
		if r.Pool.QueryRow(ctx, `SELECT command, probe FROM ao.mcp_servers WHERE id=$1 AND transport='stdio'`, t.ID).Scan(&cmd, &probe) != nil || len(cmd) == 0 {
			continue
		}
		servers = append(servers, map[string]any{"name": t.Name, "command": cmd[0], "args": cmd[1:]})
		if len(probe) > 0 {
			probes = append(probes, probe)
		}
	}
	return servers, probes, nil
}

func factoryName(tools []string) []string {
	if len(tools) == 0 {
		return nil
	}
	return []string{"factory"}
}

func (x *run) nodeName(r *Renderer, ctx context.Context) string {
	if x.WFV != nil {
		var raw []byte
		if r.Pool.QueryRow(ctx, `SELECT graph FROM ao.workflow_versions WHERE id=$1`, *x.WFV).Scan(&raw) == nil {
			if g, err := graph.Parse(raw); err == nil && g.Node(x.Node) != nil && g.Node(x.Node).Cfg.Name != "" {
				return g.Node(x.Node).Cfg.Name
			}
		}
	}
	return x.Node
}

const movesNote = "The project's workflow says which cards you may move (Who may move what): act with moves_move, moves_block, moves_unblock or moves_rerun. Move a card by yourself only when " +
	"the owner told you to in chat, a scheduled task of yours asks for it, or you were woken for it. Give the reason and say what you moved. A refusal is final. You still never decide for the owner."

// roleText is design 9.1's order: the project's goals, the common rules, the agent's instructions, the project's instructions. A part that is empty is left out (readiness refuses a run
// with empty goals, common rules or agent instructions before this is called).
func roleText(x *run) string {
	var b strings.Builder
	part := func(title, body string) {
		if strings.TrimSpace(body) != "" {
			fmt.Fprintf(&b, "# %s\n\n%s\n\n", title, strings.TrimSpace(body))
		}
	}
	part("Project goals", x.Goals)
	part("Common rules", x.CommonMD)
	part("Your instructions ("+x.AgentName+")", x.AgentMD)
	// Instructions the owner has edited are never re-seeded, so the old "never move a card" line would stay: the product says what holds now.
	if x.AgentName == "deputy-owner" && !strings.Contains(x.AgentMD, "moves_move") {
		part("Moving cards (this replaces any line above that says never to move a card)", movesNote)
	}
	if x.AgentName == "deputy-owner" && !strings.Contains(x.AgentMD, "/paranoia") {
		part("Where the source is (this replaces any line above about the source in /work)", sourceNote)
	}
	part("Project instructions", x.ProjectMD)
	if x.Kind == "chat" && x.Attended { // only here: a person typed it; a card, research or scheduled run is in no session
		b.WriteString("\n\n" + sessionLine + "\n")
	}
	return b.String()
}

func (r *Renderer) branchOf(x *run) string {
	if r.CardBranch == nil {
		return ""
	}
	return r.CardBranch(x.Slug, x.Key)
}

// gitText is what a run of a project that keeps its work in git is told about /work (design 9.4): the lines are in ready.md and, as a resumed wake reads only the delta, in every delta too (the
// engineer proposed read-only and implemented in a resumed wake whose ready.md said read-only: real run 3, R-5). "": the project keeps nothing in git.
func (r *Renderer) gitText(x *run) string {
	br := r.branchOf(x)
	if br == "" {
		return ""
	}
	var b strings.Builder
	if x.Mode == "rw" { // only what is committed on the card's branch is handed to the next agent, so the run is told (the take-back blocks the card otherwise)
		fmt.Fprintf(&b, "Work in git: /work is a git clone with the card's branch %s checked out. Commit your work on that branch before you finish (git add, git commit). Only what is committed there reaches the next agent; files left uncommitted, or commits on any other branch, are not handed on, and the run then ends Blocked.\n", br)
	}
	// the merged result is read here, not fetched: the product refreshes main in the clone before every wake (pkg/gitsync prepare)
	b.WriteString("Criteria are judged on the card's branch, not on main: the Publish step merges the branch into main after the checks pass. So never merge into main, never push to it, and never ask the owner to; read a criterion that names main as the card's branch.\n")
	b.WriteString("Main: origin/main in /work is the project's main as it was when this run started (the card's branch is in it once the card is published). Read it with git show origin/main:PATH or git diff origin/main; there is no network, so git fetch does not work.\n")
	// git worktree writes into /work, which a ro run cannot; a shared clone borrows /work's objects and is a few hundred KB of git data
	b.WriteString("To see the base beside the branch, never make a second full clone: `git clone -q --shared --no-checkout /work /state/base && git -C /state/base checkout -q --detach $(git -C /work rev-parse origin/main)`. Make one such copy and use it again (later only the checkout part). Compare commits from /work: origin/main inside /state/base can be old.\n")
	return b.String()
}

// placesAsk asks the step before the first one that writes for the places the card will change (PAR-298); submit_result refuses its result without them.
func (r *Renderer) placesAsk(ctx context.Context, x *run) (string, error) {
	if r.branchOf(x) == "" {
		return "", nil
	}
	ok, err := store.PlacesStep(ctx, r.Pool, x.ID)
	if err != nil || !ok {
		return "", err
	}
	return "Places the card will change: hand in with submit_result " + contract.PlacesForm + ". Cards that change the same place are not built side by side: name the places as narrowly as you know them, " +
		"leave out lists and documents every card adds a line to, and give an empty list when no file can be named.\n", nil
}

// readyText is /inbox/ready.md (design 9.1): what this run has and what it is refused, so the agent does not rediscover it. Facts only.
func (r *Renderer) readyText(ctx context.Context, x *run, servers, factory []string, mounts map[string]mount, files []string, resumed bool, sp contract.WakeSpec) (string, error) {
	var b strings.Builder
	chatResumed := x.CardID == 0 && sp.Verb == "deliver" && sp.Look != nil
	if resumed {
		b.WriteString("Wake: resumed. " + resumedLine + "\n\n")
	} else if chatResumed {
		b.WriteString("Wake: resumed. /inbox/delta.md says what /work holds now.\n\n")
	} else {
		b.WriteString("Wake: first on this card for you. Read this file, then recall; no delta is given.\n\n")
	}
	b.WriteString("# What you have in this run\n\n")
	b.WriteString(placesText(x, sp.Look, r.gitText(x)))
	b.WriteString("Network: only the model provider and the servers listed here. Everything else is refused.\n")
	if len(files) > 0 { // the env's tool credentials (grant files, broker fileGrants): names only, the values are in the files
		fmt.Fprintf(&b, "Secret files (read-only, for your tools, e.g. a login; use them, never print, paste or save their contents): %s\n", strings.Join(files, ", "))
	}
	b.WriteString("\n")
	if len(factory) > 0 {
		b.WriteString(FactoryHeading + "\n")
		fs := append([]string{}, factory...)
		sort.Strings(fs)
		for _, t := range fs {
			if l := contract.FactoryLine[t]; l != "" {
				fmt.Fprintf(&b, "- %s: %s\n", t, l)
			}
		}
		b.WriteString("\n")
	}
	var never []string // the owner's never-alone classes: the setting never_alone (Settings > Limits) is the one source, read here for every run (common rule 6 points at this line)
	var raw []byte
	if err := r.Pool.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key='never_alone'`).Scan(&raw); err == nil {
		json.Unmarshal(raw, &never)
	}
	if len(never) > 0 {
		fmt.Fprintf(&b, "Never alone, the owner decides: %s. Before you decide one of these, call ask_owner with options and end your turn.\n\n", strings.Join(never, "; "))
	}
	srv, err := r.serversText(ctx, x, servers, mounts)
	if err != nil {
		return "", err
	}
	session, err := r.sessionText(ctx, x)
	if err != nil {
		return "", err
	}
	srv += session
	b.WriteString(srv)
	recalled, _ := recallShort(x.RecallMD)
	b.WriteString(recallText(x.RecallStatus, recalled, x.CardID == 0))
	rules, err := r.stepRules(ctx, x) // the verdict words, what the gate asks of the step and the tester's evidence rule: the same text a resumed wake's delta carries
	if err != nil {
		return "", err
	}
	b.WriteString(r.skillsText(x))
	b.WriteString(rules)
	if !resumed { // a resumed wake has it in the delta
		ci, err := r.checksText(ctx, x)
		if err != nil {
			return "", err
		}
		b.WriteString(ci)
	}
	if len(mounts) == 0 {
		b.WriteString("Memory: none is given in this run.\n")
	}
	return b.String(), nil
}

// grantView is the part of a run's recorded grant (ao.runs.grant) the brief is written from.
type grantView struct {
	Servers []struct {
		Name     string   `json:"name"`
		Tools    []string `json:"tools"`
		Note     string   `json:"note"`
		Access   bool     `json:"access"` // of a session about a project: not reached without the owner's Allow
		Target   bool     `json:"target"`
		ReadOnly bool     `json:"read_only"`
	} `json:"servers"`
	SessionChat  int64          `json:"session_chat"`
	LeftOut      []string       `json:"left_out"`
	FactoryTools []string       `json:"factory_tools"`
	Perms        contract.Perms `json:"perms"`
	Provider     struct {
		Proxied bool `json:"proxied"`
	} `json:"provider"`
	Files []struct {
		File string `json:"file"`
	} `json:"files"`
}

// grantOf reads a run's grant: the grant itself, its tool servers' names, its secret files as the run sees them, and its memory mounts (a server whose grant names its tools).
func grantOf(raw []byte) (grant grantView, servers, files []string, mounts map[string]mount) {
	json.Unmarshal(raw, &grant)
	for _, f := range grant.Files {
		files = append(files, "/run/secrets/"+f.File)
	}
	servers = []string{}
	mounts = map[string]mount{}
	for _, sv := range grant.Servers {
		servers = append(servers, sv.Name)
		if len(sv.Tools) > 0 { // a memory mount: the grant names its tools and the one line that says what it is for
			mounts[sv.Name] = mount{sv.Tools, sv.Note}
		}
	}
	return grant, servers, files, mounts
}

// gateText is what the gates that judge this run's step ask for (pkg/evidence Brief, from the gate's own config in the run's workflow version and node, read as store.RunVerdicts reads them).
// "": the run has no workflow step, or no gate asks it for anything.
func (r *Renderer) gateText(ctx context.Context, x *run) (string, error) {
	g, err := r.graphOf(ctx, x)
	if err != nil || g == nil {
		return "", err
	}
	var kind string // the project's declared evidence kind decides which entries a gate asks of the run (evidence.Asked)
	if err := r.Pool.QueryRow(ctx, `SELECT coalesce((SELECT evidence->>'kind' FROM ao.projects WHERE id=(SELECT project_id FROM ao.cards WHERE id=$1)),'')`, x.CardID).Scan(&kind); err != nil {
		return "", err
	}
	left, err := r.leftOutText(ctx, x, g)
	if err != nil {
		return "", err
	}
	return evidence.Brief(g.GatesJudging(x.Node), x.Node, kind) + proposalText(g, x.Node) + left, nil
}

// leftOutText tells a judging step which steps this card runs without and why (PAR-56): it alone can say that the change needs one of them after all.
func (r *Renderer) leftOutText(ctx context.Context, x *run, g *graph.Graph) (string, error) {
	words := g.VerdictsAfter(x.Node)
	if words == nil {
		return "", nil
	}
	var raw, choice []byte
	err := r.Pool.QueryRow(ctx, `SELECT w.graph, c.step_choice FROM ao.cards c, ao.workflow_versions w WHERE c.id=$1 AND w.id=$2 AND c.step_choice IS NOT NULL`, x.CardID, *x.WFV).Scan(&raw, &choice)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	full, err := graph.Parse(raw)
	if err != nil {
		return "", err
	}
	ch := graph.ParseChoice(choice)
	off := full.LeftOut(ch)
	if len(off) == 0 {
		return "", nil
	}
	b := strings.Builder{}
	fmt.Fprintf(&b, "# Steps this card runs without\n\nWhy: %s\n", ch.Reason)
	for _, id := range off {
		n := full.Node(id)
		fmt.Fprintf(&b, "- %s (%s)", n.Cfg.Name, n.Cfg.Agent)
		if w := n.Cfg.NeededWhen; w != "" {
			fmt.Fprintf(&b, ": needed when %q; answered: %s", w, ch.Answers[id])
		}
		b.WriteString("\n")
	}
	if slices.Contains(words, "escalate") {
		b.WriteString("If this change needs one of them, escalate and name the step.\n\n")
	} else {
		b.WriteString("If this change needs one of them, do not pass it silently: say so in your result and name the step.\n\n")
	}
	return b.String(), nil
}

// recallText is what the starting brief says about memory (D17): the recall the product made for the card at the start, as this run's own agent, in the shape of `hms recall -format=context`. It is
// there whether or not the agent calls memory. A recall that found nothing, or could not be made, says so, so the agent knows what it has and what to do.
func recallText(status, md string, chat bool) string {
	about, asked := "card", "the card's title and description"
	if chat {
		about, asked = "your message", "your newest message from the owner"
	}
	switch status {
	case memory.RecallOK:
		return "Memory recalled for " + withThis(about) + " at the start (asked for you, with " + asked + "; a lead, check it before you rely on it):\n" + md + "\n"
	case memory.RecallEmpty:
		return "Memory recalled for " + withThis(about) + " at the start: nothing found. Call recall yourself with other words if " + map[bool]string{false: "the card touches", true: "the message touches"}[chat] + " a page, a rule or a decision.\n\n"
	case memory.RecallUnavailable:
		return "Memory was unavailable at the start of this run, so nothing was recalled for " + withThis(about) + ".\n" + md + "\n"
	}
	return ""
}

// withThis is "this card", or the words of a chat as they are.
func withThis(about string) string {
	if about == "card" {
		return "this card"
	}
	return about
}

// mount is a memory mount as the grant describes it.
type mount struct {
	tools []string
	note  string
}

// skillsText names the skills this run is given, in one line, so a transcript still says what was given (design v3 M4 §6.2): each harness loads them by its own native path
// (claude: ~/.claude/skills, pi: --skill, each mounted at /skills/<name>), so the agent is not told to read them. The names are the plan's (the agent's role skills, then the
// environment's), as folders under /skills. Facts only (design 9.1).
func (r *Renderer) skillsText(x *run) string {
	var names []string
	for _, n := range x.SkillNames {
		if m := environment.MountName(n); !slices.Contains(names, m) {
			names = append(names, m)
		}
	}
	var b strings.Builder
	if len(names) == 0 {
		b.WriteString("Skills: none are given in this run.\n")
	} else {
		b.WriteString("Skills: your harness has loaded these itself (each is read-only at /skills/<name>): " + strings.Join(names, ", ") + ".\n")
	}
	if x.SkillWrite {
		b.WriteString("Skills you may change: a clone of the skills on your own branch is at /skills-new; commit there, the owner reviews it.\n")
	}
	return b.String()
}

func orNone(s string) string {
	if s == "" {
		return "no tool is allowed in this mode"
	}
	return s
}

// proofText is the tester's evidence rule (pkg/proof, the one place that words it) for the project's declared evidence kind, with the pages the project's publish returned. Nothing for
// another role.
func (r *Renderer) proofText(ctx context.Context, x *run) string {
	var role string
	var raw, out []byte
	if r.Pool.QueryRow(ctx, `SELECT a.move_role, coalesce(p.evidence,'{}'::jsonb) FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id JOIN ao.projects p ON p.id=r.project_id WHERE r.id=$1`, x.ID).Scan(&role, &raw); role != "tester" {
		return ""
	}
	r.Pool.QueryRow(ctx, `SELECT output FROM ao.effects WHERE kind='publish' AND card_id=NULLIF($1,0) AND status IN ('done','unknown') ORDER BY started_at DESC LIMIT 1`, x.CardID).Scan(&out)
	d := proof.Parse(raw)
	pages, _ := proof.PagesUnderTest(ctx, r.Pool, x.ID, d, visitor.Touched(out))
	return proof.Brief(d, pages) + "\n"
}

// FactoryHeading starts the factory tools' list in ready.md, at a line start. The fake harness (harness/fake/run) submits a result only when it finds it, so the two are tied by a test.
const FactoryHeading = "Factory tools (server factory; each is called as mcp__factory__ followed by the name below):"
