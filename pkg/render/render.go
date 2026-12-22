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
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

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

// resumedLine tells a resumed run which kind of wake it is and where to look (rule 2 of the common rules).
const resumedLine = "This is a resumed wake: read only /inbox/delta.md (what changed since your last run); do not re-read ready.md or recall, unless you lost the text of one or do not remember your earlier run on this card: then orient as on a first wake."

// RoleMax is the largest role.md the harnesses can pass on a command line (one argument is limited to 128 KB by the kernel): a bigger one is a configuration problem in words.
const RoleMax = 100 << 10

// Renderer reads the run's row and what hangs from it.
type Renderer struct {
	Pool *pgxpool.Pool
	// CardBranch gives the branch of a card (by project slug and card key) when the project keeps its work in git, empty when it does not; nil: no project does. An rw run of such a project is told to commit on that branch (ready.md). The caller owns the branch rule (gitsync.Branch).
	CardBranch func(project, cardKey string) string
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
			coalesce(r.grant_json,'{}'::jsonb), coalesce(r.skills_commit,''), coalesce(r.skill_commits,'{}'::jsonb), av.skill_write, coalesce(r.recall_status,''), coalesce(r.recall_md,''), r.kind
		FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id JOIN ao.agent_versions av ON av.id=r.agent_version_id JOIN ao.harness_versions h ON h.id=r.harness_version_id
		JOIN ao.providers pr ON pr.id=r.provider_id JOIN ao.provider_models pm ON pm.provider_id=r.provider_id AND pm.model=r.model
		LEFT JOIN ao.projects p ON p.id=r.project_id LEFT JOIN ao.cards c ON c.id=r.card_id
		LEFT JOIN ao.goals_versions gv ON gv.id=r.goals_version_id LEFT JOIN ao.instruction_versions cv ON cv.id=r.common_version_id LEFT JOIN ao.instruction_versions pv ON pv.id=r.project_instr_ver_id
		WHERE r.run_key=$1`, runKey).Scan(&x.ID, &x.Slug, &x.Goals, &x.Key, &x.Title, &x.Body, &x.Scope, &x.Node, &x.Stage, &x.Mode, &x.AgentName, &x.AgentMD, &x.AgentSHA, &x.CommonMD, &x.CommonSHA,
		&x.ProjectMD, &x.ProjectSHA, &x.Effort, &x.Harness, &x.Model, &x.Subagent, &x.MaxTurns, &x.Context, &x.MaxOut, &x.Vision, &x.Wire, &x.BaseURL, &x.Auth, &x.Provider, &x.CardID, &wfv,
		&x.GrantRaw, &local, &commits, &x.SkillWrite, &x.RecallStatus, &x.RecallMD, &x.Kind)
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
	readyMD, err := r.readyText(ctx, x, servers, grant.FactoryTools, mounts, files, prev != nil)
	if err != nil {
		return nil, err
	}
	hist, err := r.historyText(ctx, x)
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
	role, _ := json.Marshal(roleMap)
	rm, _ := json.Marshal(resolved)
	if _, err := r.Pool.Exec(ctx, `UPDATE ao.runs SET resolved_models=$2 WHERE id=$1`, x.ID, rm); err != nil {
		return nil, err
	}
	note, pictures, err := attachmentFiles(sp, x.Vision, x.Model)
	if err != nil {
		return nil, err
	}
	text := r.wakeText(ctx, x, sp, prev != nil, note)
	out := map[string][]byte{"config/role.json": role, "config/role.md": []byte(roleMD), "inbox/ready.md": []byte(readyMD), "inbox/history.md": []byte(hist)}
	if prev != nil {
		d, err := r.deltaText(ctx, x, prev)
		if err != nil {
			return nil, err
		}
		out["inbox/delta.md"] = []byte(d)
		if !sp.Nudge {
			text += " " + resumedLine
		}
	}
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
	part("Project instructions", x.ProjectMD)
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
	return b.String()
}

// readyText is /inbox/ready.md (design 9.1): what this run has and what it is refused, so the agent does not rediscover it. Facts only.
func (r *Renderer) readyText(ctx context.Context, x *run, servers, factory []string, mounts map[string]mount, files []string, resumed bool) (string, error) {
	var b strings.Builder
	if resumed {
		b.WriteString("Wake: resumed. " + resumedLine + "\n\n")
	} else {
		b.WriteString("Wake: first on this card for you. Read this file, then recall; no delta is given.\n\n")
	}
	b.WriteString("# What you have in this run\n\n")
	if x.Mode == "rw" {
		b.WriteString("Mode: read-write. You may change files in /work.\n")
	} else {
		b.WriteString("Mode: read-only. /work cannot be written and write tools of connected servers are refused; say so in your result if the task needs a write.\n")
	}
	b.WriteString(r.gitText(x))
	b.WriteString("Directories: /work is your project checkout and working directory. /state is yours and survives between your runs on this card. /outbox is where your answer and any evidence go (evidence under /outbox/evidence/).\n")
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
	for _, s := range servers {
		if m, ok := mounts[s]; ok { // a memory mount: exactly the tools its grant lists, and its one line
			fmt.Fprintf(&b, "MCP server %s (each tool is called as mcp__%s__ followed by its name): %s\n  %s\n", s, s, strings.Join(m.tools, ", "), m.note)
			continue
		}
		rows, err := r.Pool.Query(ctx, `SELECT t.name, t.class FROM ao.mcp_tools t JOIN ao.mcp_servers m ON m.id=t.server_id WHERE m.name=$1 AND m.removed_at IS NULL ORDER BY t.name`, s)
		if err != nil {
			return "", err
		}
		var tools []string
		for rows.Next() {
			var n, c string
			rows.Scan(&n, &c)
			if x.Mode == "rw" || c == "read" {
				tools = append(tools, n+" ("+c+")")
			}
		}
		rows.Close()
		fmt.Fprintf(&b, "MCP server %s (each tool is called as mcp__%s__ followed by its name): %s\n", s, s, orNone(strings.Join(tools, ", ")))
	}
	if len(servers) > 0 {
		b.WriteString("\n")
	}
	b.WriteString(recallText(x.RecallStatus, x.RecallMD, x.CardID == 0))
	rules, err := r.stepRules(ctx, x) // the verdict words, what the gate asks of the step and the tester's evidence rule: the same text a resumed wake's delta carries
	if err != nil {
		return "", err
	}
	b.WriteString(r.skillsText(x))
	b.WriteString(rules)
	if len(mounts) == 0 {
		b.WriteString("Memory: none is given in this run.\n")
	}
	return b.String(), nil
}

// grantView is the part of a run's recorded grant (ao.runs.grant) the brief is written from.
type grantView struct {
	Servers []struct {
		Name  string   `json:"name"`
		Tools []string `json:"tools"`
		Note  string   `json:"note"`
	} `json:"servers"`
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
	awaits, err := r.awaits(ctx, x, g)
	if err != nil {
		return "", err
	}
	return evidence.Brief(g.GatesJudging(x.Node), x.Node, kind) + proposalText(g, x.Node, awaits), nil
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

// verdictText is the vocabulary of this step, read from the graph (store.RunVerdicts): the words the workflow routes on after this node. submit_result refuses any other (pkg/broker/result.go), so
// the run is told them here. Nothing for a step that no verdict condition follows: the role's own words apply.
func verdictText(words []string) string {
	if len(words) == 0 {
		return ""
	}
	return fmt.Sprintf("Verdict words for submit_result at this step: %s. The workflow routes on these and a result with any other word is refused; if you cannot finish, submit could_not_finish.\n\n", strings.Join(words, ", "))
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

// historyText is /inbox/history.md: the card, its scope, what happened to it, and the earlier runs. Cut with a statement when it is long (design 9.1).
func (r *Renderer) historyText(ctx context.Context, x *run) (string, error) {
	const maxLines = 60
	var b strings.Builder
	if x.CardID == 0 {
		return "# No card\n\nThis run is not on a card: it is a direct turn (a chat, or a check you were asked for). The message says what it is about.\n", nil
	}
	fmt.Fprintf(&b, "# Card %s: %s\n\n%s\n\n", x.Key, x.Title, strings.TrimSpace(x.Body))
	if strings.TrimSpace(x.Scope) != "" {
		fmt.Fprintf(&b, "## Scope\n\n%s\n\n", strings.TrimSpace(x.Scope))
	}
	crit, err := store.Criteria(ctx, r.Pool, x.CardID)
	if err != nil {
		return "", err
	}
	if len(crit) > 0 { // the rows a checker grades, by id; the grade and who set it are what the card shows too
		b.WriteString("## Acceptance criteria\n\n")
		for _, c := range crit {
			state := "not tested"
			if c.Passed != nil && *c.Passed {
				state = "passed, set by " + c.SetBy
			} else if c.Passed != nil {
				state = "failed, set by " + c.SetBy
			}
			fmt.Fprintf(&b, "- %s (%s): %s\n", c.ID, state, oneLine(c.Text, 2000))
		}
		b.WriteString("\n")
	}
	rows, err := r.Pool.Query(ctx, `SELECT h.at, a.name, h.kind, h.summary FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.card_id=$1 AND h.kind IN ('comment','gate','card','run') ORDER BY h.id DESC LIMIT $2`, x.CardID, maxLines+1)
	if err != nil {
		return "", err
	}
	var lines []string
	for rows.Next() {
		var at time.Time
		var who, kind, sum string
		rows.Scan(&at, &who, &kind, &sum)
		lines = append(lines, fmt.Sprintf("- %s %s (%s): %s", at.UTC().Format("2006-01-02 15:04"), who, kind, oneLine(sum, 600)))
	}
	rows.Close()
	cut := len(lines) > maxLines
	if cut {
		lines = lines[:maxLines]
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	b.WriteString("## What has happened to the card\n\n")
	if cut {
		fmt.Fprintf(&b, "(Cut: only the last %d entries are shown.)\n", maxLines)
	}
	b.WriteString(strings.Join(lines, "\n") + "\n\n")
	rr, err := r.Pool.Query(ctx, `SELECT r.id, a.name, coalesce(r.node_id,''), r.status, coalesce(r.reason,''), coalesce(r.result->>'verdict',''), coalesce(r.result->>'summary','') FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id
		WHERE r.card_id=$1 AND r.id<>$2 ORDER BY r.id DESC LIMIT 10`, x.CardID, x.ID)
	if err != nil {
		return "", err
	}
	defer rr.Close()
	b.WriteString("## Earlier runs on this card (newest first)\n\n")
	n := 0
	for rr.Next() {
		var id int64
		var who, node, st, reason, verdict, sum string
		rr.Scan(&id, &who, &node, &st, &reason, &verdict, &sum)
		b.WriteString("- " + runLine(id, who, node, st, verdict, sum, reason) + "\n")
		n++
	}
	if n == 0 {
		b.WriteString("None.\n")
	}
	return b.String(), nil
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:n] + "..."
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

// runLine words one run for history.md and delta.md: its id, agent, node and status, its verdict, and its summary or else the reason it ended.
func runLine(id int64, who, node, st, verdict, sum, reason string) string {
	l := fmt.Sprintf("R-%d %s at %s: %s", id, who, node, st)
	if verdict != "" {
		l += ", verdict " + verdict
	}
	if sum != "" {
		l += ": " + oneLine(sum, 600)
	} else if reason != "" {
		l += " (" + oneLine(reason, 300) + ")"
	}
	return l
}

// FactoryHeading starts the factory tools' list in ready.md, at a line start. The fake harness (harness/fake/run) submits a result only when it finds it, so the two are tied by a test.
const FactoryHeading = "Factory tools (server factory; each is called as mcp__factory__ followed by the name below):"
