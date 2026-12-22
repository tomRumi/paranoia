// Package seed loads the generic seed data (the placeholder provider, harness, envs, install servers, agents, settings, workflows) and the generic example projects under
// seed/projects/<slug>/project.json (the product ships none; fixture projects live in ci/fixtures/projects and load through Options.ProjectsDir). It is idempotent: running it twice changes nothing. The owner's own config (providers, models, agent versions, the owner's projects) is not
// seed data: it is the vps_config export, laid on a fresh box by `ao config import` (pkg/configexport).
package seed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/store"
)

type base struct {
	Provider struct {
		Name    string   `json:"name"`
		Wire    string   `json:"wire"`
		BaseURL string   `json:"base_url"`
		Auth    string   `json:"auth"`
		Note    string   `json:"note"`
		Models  []string `json:"models"`
	} `json:"provider"`
	Harness struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"harness"`
	Env struct {
		Name        string `json:"name"`
		ImageRef    string `json:"image_ref"`
		ImageDigest string `json:"image_digest"`
		Note        string `json:"note"`
	} `json:"env"`
	// Permissions is the permission matrix every agent starts with (pkg/contract/perms.go); an agent's own rows are laid on it. The defaults are written here and nowhere else; the Config screen shows them.
	Permissions        contract.Perms `json:"permissions"`
	Agents             []baseAgent    `json:"agents"`
	AgentInstructions  string         `json:"agent_instructions"`
	CommonInstructions string         `json:"common_instructions"`
	Settings           map[string]any `json:"settings"`
}

type project struct {
	Slug         string `json:"slug"`
	Prefix       string `json:"prefix"`
	Kind         string `json:"kind"`
	Workflow     string `json:"workflow"`
	Description  string `json:"description"`
	Goals        string `json:"goals"`
	WipLimit     int    `json:"wip_limit"`
	MaxAgents    int    `json:"max_agents"`
	ReviewRounds int    `json:"review_rounds"`
	// NeverHosts are hosts no run may ever reach (the project's real site, design 6.3). They are added to the setting egress_never_hosts when the project is first created, and never
	// again: the owner may edit that list in Settings and a later seed must not put back what was taken out.
	NeverHosts []string `json:"never_hosts"`
	// Connector names the project's connector (design 4.6; a seed project ships its executable in <projects dir>/<slug>/connector/connector for the bind check; a box installs connectors from a
	// connectors directory, ops/install-connectors.sh) and ConnectorConfig is its
	// non-secret config. The config also holds "secrets": {ENV_NAME: secret_refs name}, names only (never a value).
	Connector       string         `json:"connector"`
	ConnectorConfig map[string]any `json:"connector_config"`
	// Evidence declares the kind of proof a tester's pass rests on (pkg/proof): {"kind": "web", "url": ...}. Empty: nothing declared, and a pass says so in words.
	Evidence map[string]any `json:"evidence"`
	Cards    []struct {
		Title    string   `json:"title"`
		Body     string   `json:"body"`
		Scope    string   `json:"scope"`
		Criteria []string `json:"criteria"` // the acceptance criteria, one row each: a card without any cannot be placed, and a checker grades a card against them
	} `json:"cards"`
}

// DeputyToolsListen is where the app serves the deputy's tools (cmd/ao serveTools) and so the address of the server deputy_tools: AO_DEPUTY_TOOLS_LISTEN, by default the production
// install's. An instance install sets its own port (ops/install.sh).
func DeputyToolsListen() string {
	if a := os.Getenv("AO_DEPUTY_TOOLS_LISTEN"); a != "" {
		return a
	}
	return "127.0.0.1:8311"
}

// Install is the seed's install phase (R29 a): what belongs to this box and owner config may name, before `ao config import` lays the owner's config on it. That is the
// MCP servers of system.json (the deputy's own tools at this install's address, the browser) with their secret names, and the row of an agent that owns one of them. It writes no
// agent, rules or workflow version, so the import still finds a database it may fill. Apply runs the same phase first. The memory servers (pkg/provision Servers, from
// AO_MEMORY_URL) are the other install servers; `ao seed` writes them after this phase.
func Install(ctx context.Context, pool *pgxpool.Pool, root string) (string, error) {
	var b base
	raw, err := os.ReadFile(filepath.Join(root, "base.json"))
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return "", fmt.Errorf("base.json: %w", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var sys int64
	if err := tx.QueryRow(ctx, sysActor).Scan(&sys); err != nil {
		return "", err
	}
	msg, err := installPhase(ctx, tx, root, &b)
	if err != nil {
		return "", err
	}
	return msg, tx.Commit(ctx)
}

// sysActor makes the system actor when it is not there and reads its id.
const sysActor = `WITH i AS (INSERT INTO ao.actors(kind,name) VALUES ('system','system') ON CONFLICT (name) DO NOTHING RETURNING id) SELECT coalesce((SELECT id FROM i),(SELECT id FROM ao.actors WHERE name='system'))`

func installPhase(ctx context.Context, tx pgx.Tx, root string, b *base) (string, error) {
	rf, err := readSystem(root)
	if err != nil || rf.MCP == nil {
		return "", err
	}
	for _, s := range rf.MCP.Servers {
		if s.Agent == "" {
			continue
		}
		i := 0
		for i < len(b.Agents) && b.Agents[i].Name != s.Agent {
			i++
		}
		if i == len(b.Agents) {
			return "", fmt.Errorf("system.json: the server %s is owned by the agent %s, which base.json does not have", s.Name, s.Agent)
		}
		if _, err := ensureAgent(ctx, tx, b, i); err != nil {
			return "", err
		}
	}
	n, err := rf.MCP.apply(ctx, tx, "")
	if err != nil {
		return "", fmt.Errorf("system.json mcp: %w", err)
	}
	return fmt.Sprintf("install: %d server/tool rows", n), nil
}

// ensureAgent makes the actor and the row of the base.json agent b.Agents[i] when they are missing, without a version, and returns its id.
func ensureAgent(ctx context.Context, tx pgx.Tx, b *base, i int) (int64, error) {
	a := b.Agents[i]
	var aid int64
	if err := tx.QueryRow(ctx, `WITH i AS (INSERT INTO ao.actors(kind,name) VALUES ('agent',$1) ON CONFLICT (name) DO NOTHING RETURNING id) SELECT coalesce((SELECT id FROM i),(SELECT id FROM ao.actors WHERE name=$1))`, a.Name).Scan(&aid); err != nil {
		return 0, err
	}
	_, err := tx.Exec(ctx, `INSERT INTO ao.agents(id,name,role_summary,move_role) VALUES ($1,$2,$3,$4) ON CONFLICT (name) DO NOTHING`, aid, a.Name, a.RoleSummary, a.MoveRole)
	return aid, err
}

// Apply loads the seed directory (the repo's seed/) into the database.
func Apply(ctx context.Context, pool *pgxpool.Pool, root string, opt Options) (string, error) {
	var out []string
	var b base
	raw, err := os.ReadFile(filepath.Join(root, "base.json"))
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return "", fmt.Errorf("base.json: %w", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	x, q := stepper(ctx, tx, &err)
	var sys int64
	q(sysActor, &sys)
	if err == nil { // the install phase first, as on a fresh box (R29 a)
		var msg string
		if msg, err = installPhase(ctx, tx, root, &b); msg != "" {
			out = append(out, msg)
		}
	}
	// provider and model
	prov := baseProvider(ctx, tx, &b, x, q)
	// harness
	if opt.HarnessDir != "" {
		manifest, _ := os.ReadFile(filepath.Join(opt.HarnessDir, "manifest.json"))
		rec, herr := recordHarness(ctx, tx, b.Harness.Name, b.Harness.Version, opt.HarnessDir, manifest, opt.ContractOK, false, nil)
		if herr != nil {
			return "", herr
		}
		out = append(out, "harness "+b.Harness.Name+" "+b.Harness.Version+" tree "+rec.SHA[:12])
	}
	// the template env (what a new project's env starts as, design fn-projenv 2) and its first version; one that exists (made by migration 0700 or the GUI) is left alone
	var env int64
	q(`WITH i AS (INSERT INTO ao.envs(name,description,kind) SELECT $1,$2,'template' WHERE NOT EXISTS (SELECT 1 FROM ao.envs WHERE kind='template') RETURNING id)
		SELECT coalesce((SELECT id FROM i),(SELECT id FROM ao.envs WHERE kind='template'))`, &env, b.Env.Name, b.Env.Note)
	var haveEnvVer int
	q(`SELECT count(*) FROM ao.env_versions WHERE env_id=$1`, &haveEnvVer, env)
	if err == nil && haveEnvVer == 0 {
		err = firstTemplateVersion(ctx, tx, &b, env, sys)
	}
	if err == nil {
		err = seedTeam(ctx, tx, &b, root, prov, env, sys)
	}
	if err == nil {
		var msg string
		if msg, err = applySystem(ctx, tx, root, sys); msg != "" {
			out = append(out, msg)
		}
	}
	// workflows: one per file in graphs/; a new version only when the file's hash differs from the current version
	graphs, wmsgs, werr := seedWorkflows(ctx, tx, root, sys)
	if werr != nil {
		return "", werr
	}
	out = append(out, wmsgs...)
	// projects
	if err != nil {
		return "", err
	}
	pfiles := projectFiles(root, opt.ProjectsDir)
	for _, f := range pfiles {
		msg, perr := seedProject(ctx, tx, f, &b, graphs, env, sys)
		if perr != nil {
			return "", perr
		}
		if msg != "" {
			out = append(out, msg)
		}
	}
	if err != nil {
		return "", err
	}
	if msg, serr := seedSystemProject(ctx, tx, root, env, sys); serr != nil {
		return "", serr
	} else if msg != "" {
		out = append(out, msg)
	}
	msgs, merr := applyProjectServers(ctx, tx, root)
	if merr != nil {
		return "", merr
	}
	out = append(out, msgs...)
	if opt.NeverHostsFile != "" {
		hosts, herr := readHostsFile(opt.NeverHostsFile)
		if herr != nil {
			return "", herr
		}
		if herr := addNeverHosts(ctx, tx, hosts); herr != nil {
			return "", herr
		}
		out = append(out, fmt.Sprintf("never list: %d host(s) from the owner's file", len(hosts)))
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return strings.Join(out, "; "), nil
}

// seedSystemProject makes the system project (AO itself, kind system, slug ao, design fn-projenv 2) when there is none: workflow skeleton, inactive (no card is placed in it, Q2),
// hidden from the board. Its env is the one system.json names as system_env when that env exists and nobody owns it (the deputy's workplace), else a copy of the template.
func seedSystemProject(ctx context.Context, tx pgx.Tx, root string, template, sys int64) (string, error) {
	var pid int64
	err := tx.QueryRow(ctx, `INSERT INTO ao.projects(slug,prefix,kind,description,workflow_id,active)
		SELECT 'ao','AO','system','AO itself: the environment of chats and of the deputy (VPS and AO DevOps). Not a board.',w.id,false FROM ao.workflows w
		WHERE w.slug='skeleton' AND w.kind='template' AND NOT EXISTS (SELECT 1 FROM ao.projects WHERE kind='system') RETURNING id`).Scan(&pid)
	if err == pgx.ErrNoRows {
		return "", nil
	} else if err != nil {
		return "", err
	}
	rf, err := readSystem(root)
	if err != nil {
		return "", err
	}
	if _, err := store.GiveProjectWorkflow(ctx, tx, pid, "skeleton", sys); err != nil { // its own copy, like every project (design fn-projenv 11)
		return "", err
	}
	if rf.SystemEnv != "" {
		var envID int64
		err := tx.QueryRow(ctx, `UPDATE ao.envs SET kind='project', project_id=$2 WHERE name=$1 AND project_id IS NULL AND kind='retired' RETURNING id`, rf.SystemEnv, pid).Scan(&envID)
		if err != nil && err != pgx.ErrNoRows {
			return "", err
		}
		if err == nil {
			// like every project's env (a copy of the template), the system env runs on the template's pinned image: without a digest chat and the deputy cannot start
			if _, err := store.PinTemplateImageIfNone(ctx, tx, envID, template, sys); err != nil {
				return "", err
			}
			return "system project ao (env " + rf.SystemEnv + ")", nil
		}
	}
	if _, err := store.GiveProjectEnv(ctx, tx, pid, template, sys); err != nil {
		return "", err
	}
	return "system project ao (env copied from the template)", nil
}

// seedProject creates one project from its project.json when it does not exist yet (an existing project is left alone: the GUI's values stand), with its env slots, bound to its workflow
// now (a new project only) and in words (design 4.2: not when its first card blocks at a step), its never_hosts added to the setting, and its sample cards when it has no cards. It says what it made.
func seedProject(ctx context.Context, tx pgx.Tx, f string, b *base, graphs map[string]*graph.Graph, env, sys int64) (string, error) {
	raw, _ := os.ReadFile(f)
	var p project
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", fmt.Errorf("%s: %w", f, err)
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.projects WHERE slug=$1)`, p.Slug).Scan(&exists); err != nil {
		return "", err
	}
	// Only a project this seed creates is bound now. One that exists runs what the GUI made of it (its workflow, slots and connector may all have changed there), and the
	// engine binds it at every placement; checking it against the seed files here would fail a deploy over a choice the owner made in the GUI.
	if g := graphs[p.Workflow]; g != nil && !exists {
		var hasEnv bool // the project's env will be a copy of the template: it binds when the template has a digest
		if err := tx.QueryRow(ctx, `SELECT coalesce(ev.image_digest,'')<>'' FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.id=$1`, env).Scan(&hasEnv); err != nil {
			return "", fmt.Errorf("the template env has no version: %w", err)
		}
		bp := graph.Project{HasEnv: hasEnv, ServerSlots: map[string]bool{}}
		if m, merr := readMcp(filepath.Join(filepath.Dir(f), "mcp.json")); merr == nil { // the servers the project's own mcp.json fills are filled by the end of this seed
			for slot := range m.Slots {
				bp.ServerSlots[slot] = true
			}
		}
		if p.Connector != "" { // the connector says what it offers (design 4.2, 4.6): its manifest, asked of the executable in the seed folder (no secret, no network: manifest only reads the config)
			verbs, noop, cerr := connectorManifest(filepath.Join(filepath.Dir(f), "connector", "connector"), p.ConnectorConfig)
			if cerr != nil {
				return "", fmt.Errorf("project %s: %w", p.Slug, cerr)
			}
			bp.HasConnector, bp.ConnectorVerbs, bp.PublishIsNoop = true, verbs, noop
		}
		if errs := graph.Bind(g, bp); len(errs) > 0 {
			return "", fmt.Errorf("project %s cannot run workflow %s: %s", p.Slug, p.Workflow, strings.Join(errs, "; "))
		}
	}
	var pid int64
	var isNew bool // this seed made the project
	var conn *string
	if p.Connector != "" {
		conn = &p.Connector
	}
	cc, _ := json.Marshal(p.ConnectorConfig)
	if p.ConnectorConfig == nil {
		cc = []byte("{}")
	}
	ev, _ := json.Marshal(p.Evidence)
	if p.Evidence == nil {
		ev = []byte("{}")
	}
	if err := tx.QueryRow(ctx, `WITH i AS (INSERT INTO ao.projects(slug,prefix,kind,description,goals,workflow_id,wip_limit,max_agents,review_rounds,connector,connector_config,evidence)
		VALUES ($1,$2,$3,$4,$5,(SELECT id FROM ao.workflows WHERE slug=$6 AND kind='template'),$7,$8,$9,$10,$11,$12) ON CONFLICT (slug) DO NOTHING RETURNING id)
		SELECT coalesce((SELECT id FROM i),(SELECT id FROM ao.projects WHERE slug=$1)), EXISTS (SELECT 1 FROM i)`, p.Slug, p.Prefix, p.Kind, p.Description, p.Goals, p.Workflow, p.WipLimit, p.MaxAgents, p.ReviewRounds, conn, cc, ev).Scan(&pid, &isNew); err != nil {
		return "", err
	}
	if isNew { // the project owns its env and its workflow from the start: copies of the templates (design fn-projenv 2, 11)
		if _, err := store.GiveProjectEnv(ctx, tx, pid, env, sys); err != nil {
			return "", err
		}
		if _, err := store.GiveProjectWorkflow(ctx, tx, pid, p.Workflow, sys); err != nil {
			return "", err
		}
	}
	if !isNew && len(p.Evidence) > 0 { // the row exists: the seed's kind fills a NEVER-SET one ({}) only; an owner's choice stands, "not declared" included (the settings form stores that as {"kind":""}: the key is the decision; the rule of settings, below: insert only when missing)
		if _, err := tx.Exec(ctx, `UPDATE ao.projects SET evidence=$2 WHERE id=$1 AND NOT (evidence ? 'kind')`, pid, ev); err != nil {
			return "", err
		}
	}
	if isNew && len(p.NeverHosts) > 0 {
		if err := addNeverHosts(ctx, tx, p.NeverHosts); err != nil {
			return "", err
		}
	}
	var hasCards bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.cards WHERE project_id=$1)`, pid).Scan(&hasCards); err != nil {
		return "", err
	}
	if hasCards || len(p.Cards) == 0 { // sample cards only into an empty project
		return "", nil
	}
	for _, c := range p.Cards {
		var card int64
		if err := tx.QueryRow(ctx, `WITH n AS (UPDATE ao.projects SET next_card_no=next_card_no+1 WHERE id=$1 RETURNING next_card_no-1 AS no)
			INSERT INTO ao.cards(project_id,no,title,body_md,scope_md,stage_key,created_by,workflow_version_id) SELECT $1,no,$2,$3,$5,'backlog',$4,NULL FROM n RETURNING id`, pid, c.Title, c.Body, sys, c.Scope).Scan(&card); err != nil {
			return "", err
		}
		for _, text := range c.Criteria {
			if _, err := store.AddCriterion(ctx, tx, card, store.Writer{Actor: sys, Kind: "card"}, text); err != nil {
				return "", err
			}
		}
	}
	return fmt.Sprintf("project %s: %d sample cards", p.Slug, len(p.Cards)), nil
}

// readHostsFile reads the owner's never-hosts file: one host per line, # starts a comment, blank lines are ignored.
func readHostsFile(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the never-hosts file %s cannot be read (%w): the real site would stay reachable, so nothing is seeded", path, err)
	}
	var hosts []string
	for _, ln := range strings.Split(string(b), "\n") {
		if i := strings.IndexByte(ln, '#'); i >= 0 {
			ln = ln[:i]
		}
		for _, h := range strings.Fields(ln) {
			hosts = append(hosts, h)
		}
	}
	return hosts, nil
}

// addNeverHosts adds hosts to the setting egress_never_hosts (a JSON list the owner edits in Settings, Limits, the Never list box), keeping what is there. A host that is not a host name
// (ready.HostSyntax, the rule the box and the env editor hold) stops the seed: a fence entry the proxy cannot match would leave the real site open.
func addNeverHosts(ctx context.Context, tx pgx.Tx, add []string) error {
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key='egress_never_hosts'`).Scan(&raw); err != nil {
		return fmt.Errorf("setting egress_never_hosts: %w", err)
	}
	var have []string
	if err := json.Unmarshal(raw, &have); err != nil {
		return fmt.Errorf("setting egress_never_hosts is not a list: %w", err)
	}
	seen := map[string]bool{}
	for _, h := range have {
		seen[strings.ToLower(h)] = true
	}
	for _, h := range add {
		if h = strings.TrimSpace(h); h != "" && !ready.HostSyntax(h) {
			return fmt.Errorf("never-list host %q is not a host name (letters, digits, dots and dashes; a leading dot covers a domain; no port, no star, no slash): nothing is seeded", h)
		}
		if h != "" && !seen[strings.ToLower(h)] {
			seen[strings.ToLower(h)] = true
			have = append(have, h)
		}
	}
	b, _ := json.Marshal(have)
	_, err := tx.Exec(ctx, `UPDATE ao.settings SET value=$1 WHERE key='egress_never_hosts'`, b)
	return err
}

// textOf reads a seed text file (root/rel); a missing file is the fallback from base.json (a seed directory of an older shape still seeds).
func textOf(root, rel, fallback string) string {
	if b, err := os.ReadFile(filepath.Join(root, rel)); err == nil && strings.TrimSpace(string(b)) != "" {
		return strings.TrimSpace(string(b)) + "\n"
	}
	return fallback
}

func shaOf(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// systemFile is seed/system.json (optional): what the product itself brings besides base.json. The tool images' environments, the install's own MCP servers, and the system
// project's env. No provider, model or agent version: those are the owner's choice, made in the GUI or restored from the vps_config export.
type systemFile struct {
	// MCP: servers every project may use (a browser's), by the same shape as a project's mcp.json
	MCP *mcpFile `json:"mcp"`
	// SystemEnv names the env of Envs that is the system project's (the deputy's workplace, design fn-projenv 7); the others are kept as retired envs.
	SystemEnv string `json:"system_env"`
	Envs      []struct {
		Name, Note string
		ImageRef   string   `json:"image_ref"`
		Tools      []string `json:"tools"`   // the stdio MCP servers the image carries
		Browser    bool     `json:"browser"` // the browser's seccomp profile, and readiness starts the browser once
		Memory     string   `json:"memory"`
		Pids       int      `json:"pids"`
	}
}

// readSystem reads root/system.json; a seed directory without one has nothing of it.
func readSystem(root string) (systemFile, error) {
	var sf systemFile
	raw, err := os.ReadFile(filepath.Join(root, "system.json"))
	if os.IsNotExist(err) {
		return sf, nil
	} else if err != nil {
		return sf, err
	}
	if err := json.Unmarshal(raw, &sf); err != nil {
		return sf, fmt.Errorf("system.json: %w", err)
	}
	return sf, nil
}

// applySystem adds the environments of the product's tool images (seed/system.json). It only adds: an environment that exists is left as the GUI has it. Its egress list starts empty:
// the hosts follow the owner's providers. An environment's image digest is NOT known here (the image is built on the box); `ao admin env-image` records it as a new version.
func applySystem(ctx context.Context, tx pgx.Tx, root string, sys int64) (string, error) {
	rf, err := readSystem(root)
	if err != nil {
		return "", err
	}
	for _, e := range rf.Envs {
		var id int64
		if err := tx.QueryRow(ctx, `WITH i AS (INSERT INTO ao.envs(name,description,kind) VALUES ($1,$2,'retired') ON CONFLICT (name) DO NOTHING RETURNING id) SELECT coalesce((SELECT id FROM i),(SELECT id FROM ao.envs WHERE name=$1))`, e.Name, e.Note).Scan(&id); err != nil {
			return "", err
		}
		var have int
		tx.QueryRow(ctx, `SELECT count(*) FROM ao.env_versions WHERE env_id=$1`, id).Scan(&have)
		if have > 0 {
			continue
		}
		tools, _ := json.Marshal(nz(e.Tools))
		mem, pids := e.Memory, e.Pids
		if mem == "" {
			mem = "1g"
		}
		if pids == 0 {
			pids = 512
		}
		var ev int64
		ref, dig, err := contract.SplitImage(e.ImageRef, "")
		if err != nil {
			return "", fmt.Errorf("env %s: %w", e.Name, err)
		}
		if err := tx.QueryRow(ctx, `INSERT INTO ao.env_versions(env_id,version,image_ref,image_digest,egress,tools,browser,memory,pids,note,created_by) VALUES ($1,1,$2,nullif($3,''),'[]',$4,$5,$6,$7,$8,$9) RETURNING id`, id, ref, dig, tools, e.Browser, mem, pids, e.Note, sys).Scan(&ev); err != nil {
			return "", err
		}
		if _, err := tx.Exec(ctx, `UPDATE ao.envs SET current_version_id=$2 WHERE id=$1`, id, ev); err != nil {
			return "", err
		}
	}
	// the servers of system.json (rf.MCP) are the install phase's (installPhase)
	if len(rf.Envs) == 0 {
		return "", nil
	}
	return fmt.Sprintf("system: %d envs", len(rf.Envs)), nil
}

// stepper returns the two helpers a seed is written with: x runs a statement and q reads one row into dst (a pointer, or a []any for several columns). The first error is kept in *err and every
// later call does nothing, so a run of steps reads straight down and the caller looks at the error once.
func stepper(ctx context.Context, tx pgx.Tx, err *error) (x func(string, ...any), q func(string, any, ...any)) {
	x = func(sql string, a ...any) {
		if *err == nil {
			_, *err = tx.Exec(ctx, sql, a...)
		}
	}
	q = func(sql string, dst any, a ...any) {
		if *err != nil {
			return
		}
		if ds, ok := dst.([]any); ok { // several columns
			*err = tx.QueryRow(ctx, sql, a...).Scan(ds...)
			return
		}
		*err = tx.QueryRow(ctx, sql, a...).Scan(dst)
	}
	return
}

// firstTemplateVersion is version 1 of the template env: the seed's image reference without a digest and its digest apart (contract.SplitImage; a reference with another digest than the seed's is refused).
func firstTemplateVersion(ctx context.Context, tx pgx.Tx, b *base, env, sys int64) error {
	ref, dig, err := contract.SplitImage(b.Env.ImageRef, b.Env.ImageDigest)
	if err != nil {
		return fmt.Errorf("seed env image: %w", err)
	}
	var ev int64
	if err := tx.QueryRow(ctx, `INSERT INTO ao.env_versions(env_id,version,image_ref,image_digest,note,created_by) VALUES ($1,1,$2,$3,$4,$5) RETURNING id`, env, ref, dig, b.Env.Note, sys).Scan(&ev); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE ao.envs SET current_version_id=$2 WHERE id=$1`, env, ev)
	return err
}

// seedTeam adds the agents (an actor, the agent, a first version on the seed's provider, model and harness), the common rules and the settings. Each is added only when it is missing: what the GUI
// changed afterwards stands, and a seed version nobody edited gets the generic factory tools of the seed.
func seedTeam(ctx context.Context, tx pgx.Tx, b *base, root string, prov, env, sys int64) error {
	var err error
	x, q := stepper(ctx, tx, &err)
	for i, a := range b.Agents {
		var aid int64
		if err == nil {
			aid, err = ensureAgent(ctx, tx, b, i)
		}
		var have int
		q(`SELECT count(*) FROM ao.agent_versions WHERE agent_id=$1`, &have, aid)
		text := textOf(root, filepath.Join("agents", a.Name, "instructions.md"), b.AgentInstructions)
		if err == nil && have == 0 {
			var vid int64
			q(`INSERT INTO ao.agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,effort,harness_name,default_env_id,permissions,open_web,no_tool_servers,browser,note,created_by)
				VALUES ($1,1,$2,$3,$4,$5,'low',$6,$7,$9,$10,$11,$12,'seed',$8) RETURNING id`, &vid, aid, text, shaOf(text), prov, b.Provider.Models[0], b.Harness.Name, env, sys, b.Permissions.Merge(a.Permissions), a.OpenWeb, a.NoToolServers, a.Browser)
			x(`UPDATE ao.agents SET current_version_id=$2 WHERE id=$1`, aid, vid)
		} else if err == nil {
			// The role text moved from a placeholder to the seed's own file (M5.1): an agent whose current version was written by the system (the seed or `ao skills seed`, never the Setup page)
			// and still holds an older seed text gets the new text as the next version. A version the owner saved is never touched.
			x(`WITH cur AS (SELECT av.*, a.id AS aid FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.id=$1 AND av.created_by=$2 AND av.instructions_sha<>$4),
				nv AS (INSERT INTO ao.agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,subagent_model,effort,harness_name,default_env_id,max_turns,skills,skill_write,permissions,open_web,accept_token_exposure,no_tool_servers,browser,note,created_by)
				  SELECT aid,version+1,$3,$4,provider_id,model,subagent_model,effort,harness_name,default_env_id,max_turns,skills,skill_write,permissions,open_web,accept_token_exposure,no_tool_servers,browser,'seed: role text',created_by FROM cur RETURNING id,agent_id)
				UPDATE ao.agents SET current_version_id=nv.id FROM nv WHERE ao.agents.id=nv.agent_id`, aid, sys, text, shaOf(text))
		}
	}
	// common rules
	common := textOf(root, filepath.Join("shared", "common.md"), b.CommonInstructions)
	var haveCommon int
	q(`SELECT count(*) FROM ao.instruction_versions WHERE project_id IS NULL`, &haveCommon)
	if err == nil && haveCommon == 0 {
		x(`INSERT INTO ao.instruction_versions(project_id,version,body_md,sha,note,created_by) VALUES (NULL,1,$1,$2,'seed',$3)`, common, shaOf(common), sys)
	} else if err == nil { // as for an agent: the system's own older text becomes the next version, the owner's never
		x(`INSERT INTO ao.instruction_versions(project_id,version,body_md,sha,note,created_by)
			SELECT NULL,version+1,$1,$2,'seed: common rules',created_by FROM ao.instruction_versions WHERE project_id IS NULL AND created_by=$3 AND sha<>$2
			  AND version=(SELECT max(version) FROM ao.instruction_versions WHERE project_id IS NULL)`, common, shaOf(common), sys)
	}
	// settings: only when no row exists, so the GUI's value is never overwritten
	keys := make([]string, 0, len(b.Settings))
	for k := range b.Settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v, _ := json.Marshal(b.Settings[k])
		x(`INSERT INTO ao.settings(key,value,updated_by) VALUES ($1,$2,$3) ON CONFLICT (key) DO NOTHING`, k, v, sys)
	}
	return err
}

// baseProvider makes the install's provider and its models, and returns its id. A provider a person removed stays removed (its row is a tombstone, migration 0739; agent versions made
// on it still point at that row), so then nothing is written and the id is the row's.
func baseProvider(ctx context.Context, tx pgx.Tx, b *base, x func(string, ...any), q func(string, any, ...any)) (prov int64) {
	if removed(ctx, tx, "providers", b.Provider.Name) {
		q(`SELECT id FROM ao.providers WHERE name=$1 ORDER BY id DESC LIMIT 1`, &prov, b.Provider.Name)
		return prov
	}
	q(`WITH i AS (INSERT INTO ao.providers(name,wire,base_url,auth,note) VALUES ($1,$2,$3,$4,$5) ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING RETURNING id) SELECT coalesce((SELECT id FROM i),(SELECT id FROM ao.providers WHERE name=$1 AND removed_at IS NULL))`,
		&prov, b.Provider.Name, b.Provider.Wire, b.Provider.BaseURL, b.Provider.Auth, b.Provider.Note)
	for _, m := range b.Provider.Models {
		x(`INSERT INTO ao.provider_models(provider_id,model) VALUES ($1,$2) ON CONFLICT DO NOTHING`, prov, m)
	}
	return prov
}
