package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
)

// PlanKey names the run whose inputs PlanInputs loads: a run that exists (Run, everything pinned on its row when the engine added it), or a run that would start now for a
// node of a project's workflow (Project and Node: the project's current environment and workflow versions, the node's agent and mode).
type PlanKey struct {
	Run           int64
	Project, Node string
	Agent, Mode   string // with CardLess: the agent by name and the mode the run would start in
	CardLess      bool
}

// RunPlanKey is the key of an existing run.
func RunPlanKey(run int64) PlanKey { return PlanKey{Run: run} }

// WouldBePlanKey is the key of a run that would start now for node of the project's workflow.
func WouldBePlanKey(project, node string) PlanKey { return PlanKey{Project: project, Node: node} }

// CardLessPlanKey is the key of the run with no card (a chat, a check) that agent would start now in mode, in the project's current environment; an empty project is the system project
// (found by its kind), the workplace of every such run (pkg/chat Env). Such a run has no node, so no slot of a workflow reaches it.
func CardLessPlanKey(project, agent, mode string) PlanKey {
	return PlanKey{Project: project, Agent: agent, Mode: mode, CardLess: true}
}

// Querier reads: a pool or a transaction.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// PlanInputs is the ONE read of what a run gets (design v3 M4 §3.2): environment.Compose takes what it returns. The run key, the would-be key of a step and the card-less key differ only
// in which versions they read and which node (a run with no card has none), so a run and the page or the policy that says what it would get read the same rows.
func PlanInputs(ctx context.Context, q Querier, k PlanKey) (environment.Inputs, error) {
	var in environment.Inputs
	var graph []byte
	var node *string
	var err error
	switch {
	case k.Run != 0:
		err = q.QueryRow(ctx, `SELECT coalesce(p.slug,''), coalesce(r.mode,''), r.agent_id, r.card_id IS NULL, r.node_id, r.env_version_id, wv.graph,
				r.kind='chat' AND EXISTS (SELECT 1 FROM ao.chats ch WHERE ch.id=r.chat_id AND ch.project_id IS NOT NULL)
			FROM ao.runs r LEFT JOIN ao.projects p ON p.id=r.project_id LEFT JOIN ao.workflow_versions wv ON wv.id=r.workflow_version_id WHERE r.id=$1`, k.Run).
			Scan(&in.Project, &in.Mode, &in.Agent, &in.CardLess, &node, &in.Env.Version, &graph, &in.Session)
	case k.CardLess:
		in.Mode, in.CardLess = k.Mode, true
		err = q.QueryRow(ctx, `SELECT p.slug, e.current_version_id FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id WHERE p.archived_at IS NULL AND CASE WHEN $1='' THEN p.kind='system' ELSE p.slug=$1 END`, k.Project).
			Scan(&in.Project, &in.Env.Version)
		if err == nil {
			in.Agent, err = agentID(ctx, q, k.Agent)
		}
	default:
		node = &k.Node
		err = q.QueryRow(ctx, `SELECT p.slug, e.current_version_id, wv.graph
			FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id LEFT JOIN ao.workflows w ON w.id=p.workflow_id LEFT JOIN ao.workflow_versions wv ON wv.id=w.current_version_id WHERE p.slug=$1`, k.Project).
			Scan(&in.Project, &in.Env.Version, &graph)
	}
	if err != nil {
		return in, fmt.Errorf("the plan of %+v: %w", k, err)
	}
	if node != nil {
		in.Node = *node
		if graph != nil { // a run with no node, or a workflow version with no graph, has no slots
			in.Workflow = workflowSlots(graph)
		}
	}
	if k.Run == 0 && !k.CardLess {
		if err := wouldBeRun(ctx, q, graph, &in); err != nil {
			return in, err
		}
	}
	if err := loadPlanEnv(ctx, q, &in.Env); err != nil {
		return in, err
	}
	if err := loadPlanAgent(ctx, q, k, &in); err != nil {
		return in, err
	}
	if in.Names, err = credentialNames(ctx, q, in.Env.Files); err != nil {
		return in, err
	}
	if in.Targets, err = loadTargets(ctx, q, in.Project); err != nil {
		return in, err
	}
	if in.AllSkills, err = allSkillSources(ctx, q); err != nil {
		return in, err
	}
	in.Servers, err = planServers(ctx, q)
	return in, err
}

// allSkillSources are the skill sources whose switch "every run gets all its skills" is on (skill_sources.all_skills), local first.
func allSkillSources(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT name FROM ao.skill_sources WHERE all_skills AND removed_at IS NULL ORDER BY kind <> 'local', name`)
	if err != nil {
		return nil, fmt.Errorf("the skill sources that give every run all their skills: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// loadPlanAgent reads the harness and role skills of the run's agent version: a run's own (pinned at Add with its harness version), or for a would-be run the agent's current
// version and its harness's current version, as the engine would pin them now (pkg/engine addRun).
func loadPlanAgent(ctx context.Context, q Querier, k PlanKey, in *environment.Inputs) error {
	var harness, version, baseURL string
	var recorded []string
	var err error
	if k.Run != 0 {
		err = q.QueryRow(ctx, `SELECT av.harness_name, coalesce(hv.version,''), av.skills, av.no_tool_servers, pr.name, pr.base_url, pr.egress_hosts FROM ao.runs r JOIN ao.agent_versions av ON av.id=r.agent_version_id
			JOIN ao.providers pr ON pr.id=r.provider_id LEFT JOIN ao.harness_versions hv ON hv.id=r.harness_version_id WHERE r.id=$1`, k.Run).Scan(&harness, &version, &in.Role, &in.NoToolServers, &in.Provider.Name, &baseURL, &recorded)
	} else {
		err = q.QueryRow(ctx, `SELECT av.harness_name, coalesce((SELECT hv.version FROM ao.harness_versions hv WHERE hv.name=av.harness_name AND hv.is_current),''), av.skills, av.no_tool_servers, pr.name, pr.base_url, pr.egress_hosts
			FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id JOIN ao.providers pr ON pr.id=av.provider_id WHERE a.id=$1`, in.Agent).Scan(&harness, &version, &in.Role, &in.NoToolServers, &in.Provider.Name, &baseURL, &recorded)
	}
	if err != nil {
		return fmt.Errorf("the agent version of the plan of %+v: %w", k, err)
	}
	in.Harness = strings.TrimSpace(harness + " " + version)
	in.Provider.Hosts = environment.ProviderHosts(recorded, baseURL)
	return nil
}

// credentialNames are the names the pages show of the credentials the environment's files name (the label, else the row's name; names only: the vault holds the values).
func credentialNames(ctx context.Context, q Querier, files []environment.FileUse) (map[int64]string, error) {
	ids := make([]int64, 0, len(files))
	for _, f := range files {
		ids = append(ids, f.Secret)
	}
	out := map[int64]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT id, coalesce(nullif(label,''), name) FROM ao.secret_refs WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

// RecordedPlan is the plan the grant recorded on the run (runs.plan) and the number of the environment version the run was started with. ok is false for a run started before
// plans were recorded (migration 0732): it has none, and its grant was built when it opened.
func RecordedPlan(ctx context.Context, q Querier, run int64) (p environment.RunPlan, envVersion int, ok bool, err error) {
	var raw []byte
	if err = q.QueryRow(ctx, `SELECT r.plan, coalesce(ev.version,0) FROM ao.runs r LEFT JOIN ao.env_versions ev ON ev.id=r.env_version_id WHERE r.id=$1`, run).Scan(&raw, &envVersion); err != nil {
		return p, 0, false, fmt.Errorf("the recorded plan of run %d: %w", run, err)
	}
	p, ok, err = environment.ReadRecord(raw)
	return p, envVersion, ok, err
}

// RecordedReceived is what the run received (runs.received, migration 0733) with its harness's always-present set, from the proof its harness version was installed with
// (harness_versions.proof .always, measured by the release's proof). ok is false for a run with nothing recorded.
func RecordedReceived(ctx context.Context, q Querier, run int64) (r environment.Received, ok bool, err error) {
	var raw, always []byte
	if err = q.QueryRow(ctx, `SELECT r.received, hv.proof->'always' FROM ao.runs r LEFT JOIN ao.harness_versions hv ON hv.id=r.harness_version_id WHERE r.id=$1`, run).Scan(&raw, &always); err != nil {
		return r, false, fmt.Errorf("what run %d received: %w", run, err)
	}
	var set []string
	if len(always) > 0 {
		if err := json.Unmarshal(always, &set); err != nil {
			return r, false, fmt.Errorf("the always-present skills of run %d's harness proof cannot be read: %w", run, err)
		}
	}
	return environment.ReadReceived(raw, set)
}

// RecordHarnessReceived is the ONE write of what the harness says it was given (design v3 M4 §6.3, its /outbox/received.json): it goes beside the launcher's half in runs.received,
// where the run page compares both with the plan. The engine (card runs) and the chat runner (chat and check runs) both end a run through it. The file is the agent's, so what is
// stored is never its bytes: environment.CleanReceived reads it into the names shape (a value that cannot be, or names no source, is stored as {"unreadable": reason}, which environment.ReadReceived reads back as Invalid), so it cannot fail the write.
// Nothing read: nothing written.
//
// red is the broker's one redaction of the run's own secret values (the same the pages use for a run's diff): a name that carries a value of the run's is stored with it taken out. When
// the broker cannot answer, no name is kept ({"unreadable": ...}): fail closed. A nil red (an instance without a broker) stores the names as cleaned.
func RecordHarnessReceived(ctx context.Context, q Execer, run int64, raw []byte, red Redactor) error {
	if len(raw) == 0 {
		return nil
	}
	var half any
	if r, why := environment.CleanReceived(raw); why != "" {
		half = map[string]string{"unreadable": why}
	} else if r, err := redactReceived(ctx, q, run, r, red); err != nil {
		half = map[string]string{"unreadable": "the broker could not take the run's secrets out of the names: " + err.Error()}
	} else {
		half = r
	}
	b, err := json.Marshal(half)
	if err != nil {
		return fmt.Errorf("record what run %d's harness received: %w", run, err)
	}
	if _, err := q.Exec(ctx, `UPDATE ao.runs SET received=coalesce(received,'{}'::jsonb) || jsonb_build_object('harness', $2::jsonb) WHERE id=$1 AND log_deleted_at IS NULL`, run, string(b)); err != nil {
		return fmt.Errorf("record what run %d's harness received: %w", run, err)
	}
	return nil
}

// planNode is what PlanInputs reads of a graph: each node's slots, and (for a would-be run) whose run it is and in which mode. A graph that cannot be read gives no slots, as it always did.
type planNode struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Cfg  struct {
		Name     string   `json:"name"`
		Agent    string   `json:"agent"`
		Approver string   `json:"approver"`
		Mode     string   `json:"mode"`
		MCP      []string `json:"mcp"`
	} `json:"cfg"`
}

func readNodes(graph []byte) []planNode {
	var g struct {
		Nodes []planNode `json:"nodes"`
	}
	if json.Unmarshal(graph, &g) != nil {
		return nil
	}
	return g.Nodes
}

func workflowSlots(graph []byte) []environment.NodeSlots {
	var out []environment.NodeSlots
	for _, n := range readNodes(graph) {
		out = append(out, environment.NodeSlots{ID: n.ID, Slots: n.Cfg.MCP})
	}
	return out
}

// agentID is the id of the agent by its name, as the engine and the chat runner find it: one that is archived is not there.
func agentID(ctx context.Context, q Querier, name string) (id int64, err error) {
	err = q.QueryRow(ctx, `SELECT id FROM ao.agents WHERE name=$1 AND archived_at IS NULL`, name).Scan(&id)
	return id, err
}

// wouldBeRun is the agent and mode of the run the engine would add for the node now (pkg/engine startRun): an agent node's agent in its mode, a gate's approver read-only.
func wouldBeRun(ctx context.Context, q Querier, graph []byte, in *environment.Inputs) error {
	for _, n := range readNodes(graph) {
		if n.ID != in.Node {
			continue
		}
		agent, mode := n.Cfg.Agent, n.Cfg.Mode
		if n.Type == "gate" {
			agent, mode = n.Cfg.Approver, "ro"
		}
		in.Mode = mode
		var err error
		if in.Agent, err = agentID(ctx, q, agent); err != nil {
			return fmt.Errorf("the node %s of %s names the agent %q: %w", n.ID, in.Project, agent, err)
		}
		return nil
	}
	return fmt.Errorf("the workflow of %s has no node %q", in.Project, in.Node)
}

// loadPlanEnv reads the environment version, with the project's skills and slot answers it holds (env_versions.slots; what cannot be read answers nothing, as before 0731).
func loadPlanEnv(ctx context.Context, q Querier, env *environment.Environment) error {
	var tools, secrets, slots, egress []byte
	var digest string
	if err := q.QueryRow(ctx, `SELECT mcp_server_ids, allow_dangerous, coalesce(tools,'[]'::jsonb), secrets, slots, skills, version, coalesce(egress,'[]'::jsonb), coalesce(image_ref,''), coalesce(image_digest,'')
		FROM ao.env_versions WHERE id=$1`, env.Version).
		Scan(&env.Extra, &env.AllowDangerous, &tools, &secrets, &slots, &env.Skills, &env.Number, &egress, &env.Image, &digest); err != nil {
		return fmt.Errorf("environment version %d: %w", env.Version, err)
	}
	if digest != "" {
		img, err := contract.PinnedImage(env.Image, digest)
		if err != nil {
			return fmt.Errorf("environment version %d: %w", env.Version, err)
		}
		env.Image = img
	}
	env.Carried = environment.CarriedTools(tools)
	json.Unmarshal(egress, &env.Egress) // an egress list that cannot be read lists no host, as the environment page shows it
	if len(secrets) > 0 {
		if err := json.Unmarshal(secrets, &env.Files); err != nil {
			env.Files, env.FilesUnreadable = nil, err.Error()
		}
	}
	env.Slots, _ = environment.ParseSlots(slots)
	return nil
}

func planServers(ctx context.Context, q Querier) (map[int64]environment.Server, error) {
	rows, err := q.Query(ctx, `SELECT id, name, transport, all_runs, coalesce(agent_id,0) FROM ao.mcp_servers WHERE removed_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]environment.Server{}
	for rows.Next() {
		var s environment.Server
		if err := rows.Scan(&s.ID, &s.Name, &s.Kind, &s.AllRuns, &s.Owner); err != nil {
			return nil, err
		}
		out[s.ID] = s
	}
	return out, rows.Err()
}

// Redactor takes a run's own secret values out of a text, as the broker (which alone knows them) answers; an error means the text could not be cleaned and must not be kept.
type Redactor interface {
	Redact(ctx context.Context, runKey string, text []byte) ([]byte, error)
}

// CleanQuote is an agent's text before it is quoted into a stored reason or record (PAR-238): the run's own values out by the broker, then secret shapes by mask, which works without a
// broker. On an error, and with no mask, the text must not be quoted. Bound it after this, never before.
func CleanQuote(ctx context.Context, red Redactor, mask func([]byte) []byte, runKey, text string) (string, error) {
	if mask == nil {
		return "", errors.New("no mask for secret shapes")
	}
	b := []byte(text)
	if red != nil {
		var err error
		if b, err = red.Redact(ctx, runKey, b); err != nil {
			return "", err
		}
	}
	return string(mask(b)), nil
}

// redactReceived passes every name of the harness half through the broker in one call (a NUL joins them: cleaned names hold none) and puts the answers back in place.
func redactReceived(ctx context.Context, q Execer, run int64, r environment.Received, red Redactor) (environment.Received, error) {
	if red == nil {
		return r, nil
	}
	lists := []*[]string{&r.Skills, &r.RepoSkills, &r.Tools, &r.SecretFiles, &r.EnvNames}
	all := []string{r.Source}
	for _, l := range lists {
		all = append(all, *l...)
	}
	var key string
	if err := q.QueryRow(ctx, `SELECT run_key FROM ao.runs WHERE id=$1`, run).Scan(&key); err != nil {
		return r, err
	}
	out, err := red.Redact(ctx, key, []byte(strings.Join(all, "\x00")))
	if err != nil {
		return r, err
	}
	back := strings.Split(string(out), "\x00")
	if len(back) != len(all) {
		return r, errors.New("the broker's answer does not match the names asked")
	}
	r.Source, back = back[0], back[1:]
	for _, l := range lists {
		*l, back = back[:len(*l)], back[len(*l):]
	}
	return r, nil
}
