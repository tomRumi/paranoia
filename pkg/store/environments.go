package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	dagents "agent_orchestrator/pkg/domain/agents"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

// environmentRepo is the Postgres integrations.EnvironmentRepo: the SQL of the Environment form (design v3 M4 §4).
type environmentRepo repos

func (r repos) Environments() integrations.EnvironmentRepo { return environmentRepo(r) }

func (e environmentRepo) Get(ctx context.Context, name string) (environment.Current, error) {
	var c environment.Current
	var tools, egress, secrets, slots []byte
	err := e.q.QueryRow(ctx, `SELECT e.name, e.kind, coalesce(p.slug,''), coalesce(p.kind,''), ev.version, ev.image_ref, coalesce(ev.image_digest,''), coalesce(ev.tools,'[]'::jsonb),
		ev.memory, ev.cpus::float8, ev.pids, ev.state_max_mb, ev.browser, ev.allow_dangerous, ev.note, ev.egress, ev.secrets, ev.mcp_server_ids, ev.slots, ev.skills, ev.cache_folders, ev.cache_command
		FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id LEFT JOIN ao.projects p ON p.id=e.project_id WHERE e.name=$1`, name).
		Scan(&c.Name, &c.Kind, &c.Project, &c.ProjectKind, &c.Version, &c.Image.Ref, &c.Image.Digest, &tools, &c.Limits.Memory, &c.Limits.CPUs, &c.Limits.Pids, &c.Limits.StateMB,
			&c.Browser, &c.Dangerous, &c.Note, &egress, &secrets, &c.Extra, &slots, &c.Skills, &c.CacheFolders, &c.CacheCommand)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, contract.Refuse(404, "There is no environment %q with a saved version.", name)
	}
	if err != nil {
		return c, err
	}
	c.Image.Carried = environment.CarriedTools(tools)
	if err := json.Unmarshal(egress, &c.Egress); err != nil {
		return c, fmt.Errorf("the egress list of environment %s v%d cannot be read: %w", name, c.Version, err)
	}
	if err := json.Unmarshal(secrets, &c.Files); err != nil {
		return c, fmt.Errorf("the secret files of environment %s v%d cannot be read: %w", name, c.Version, err)
	}
	if c.Slots, err = environment.ParseSlots(slots); err != nil {
		return c, fmt.Errorf("environment %s v%d: %w", name, c.Version, err)
	}
	if len(c.CacheFolders) > 0 && c.Project != "" {
		if c.Cache, err = e.cacheState(ctx, c.Project); err != nil {
			return c, err
		}
	}
	return c, nil
}

func (e environmentRepo) cacheState(ctx context.Context, project string) (s environment.CacheState, err error) {
	var built *time.Time
	err = e.q.QueryRow(ctx, `SELECT coalesce(r.commit_sha,''), r.ended_at, coalesce(r.bytes,0), coalesce(k.layers_bytes,0), coalesce(k.note,''), coalesce(CASE WHEN l.state='failed' THEN l.reason END,'')
		FROM ao.projects p LEFT JOIN ao.build_cache k ON k.project_id=p.id
		LEFT JOIN LATERAL (SELECT commit_sha, ended_at, bytes FROM ao.build_bases WHERE project_id=p.id AND state='ready' AND removed_at IS NULL ORDER BY id DESC LIMIT 1) r ON true
		LEFT JOIN LATERAL (SELECT state, reason FROM ao.build_bases WHERE project_id=p.id AND state<>'filling' ORDER BY id DESC LIMIT 1) l ON true
		WHERE p.slug=$1 AND p.archived_at IS NULL`, project).Scan(&s.Commit, &built, &s.Bytes, &s.LayersBytes, &s.Note, &s.Failed)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, nil
	}
	if built != nil {
		s.BuiltAt = *built
	}
	return s, err
}

func (e environmentRepo) OfProject(ctx context.Context, slug string) (string, error) {
	var name string
	err := e.q.QueryRow(ctx, `SELECT e.name FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.slug=$1 AND p.archived_at IS NULL`, slug).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", contract.Refuse(404, "The project %s has no environment of its own.", slug)
	}
	return name, err
}

func (e environmentRepo) OfSystem(ctx context.Context) (string, error) {
	var name string
	err := e.q.QueryRow(ctx, `SELECT e.name FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.kind='system' AND p.archived_at IS NULL`).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", contract.Refuse(404, "This app has no system project with an environment.")
	}
	return name, err
}

func (e environmentRepo) Versions(ctx context.Context, name string, n int) ([]environment.VersionRow, error) {
	rows, err := e.q.Query(ctx, `SELECT ev.version, ac.name, to_char(ev.created_at AT TIME ZONE 'UTC','Mon DD HH24:MI "UTC"'), ev.note, ev.image_ref FROM ao.env_versions ev JOIN ao.envs e ON e.id=ev.env_id
		JOIN ao.actors ac ON ac.id=ev.created_by WHERE e.name=$1 ORDER BY ev.version DESC LIMIT $2`, name, n)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (environment.VersionRow, error) {
		var v environment.VersionRow
		return v, row.Scan(&v.Version, &v.Who, &v.At, &v.Note, &v.Image)
	})
}

func (e environmentRepo) Workflow(ctx context.Context, project string) ([]environment.WorkflowNode, []environment.AgentRole, error) {
	var graph []byte
	err := e.q.QueryRow(ctx, `SELECT coalesce(wv.graph,'{}'::jsonb) FROM ao.projects p LEFT JOIN ao.workflows w ON w.id=p.workflow_id LEFT JOIN ao.workflow_versions wv ON wv.id=w.current_version_id
		WHERE p.slug=$1`, project).Scan(&graph)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, contract.Refuse(404, "There is no project %s.", project)
	}
	if err != nil {
		return nil, nil, err
	}
	var nodes []environment.WorkflowNode
	var names []string
	for _, n := range readNodes(graph) {
		agent, mode := n.Cfg.Agent, n.Cfg.Mode
		switch n.Type {
		case "gate":
			agent, mode = n.Cfg.Approver, "ro"
		case "agent":
		default:
			continue
		}
		nodes = append(nodes, environment.WorkflowNode{ID: n.ID, Name: n.Cfg.Name, Agent: agent, Mode: mode, Slots: n.Cfg.MCP})
		names = append(names, agent)
	}
	rows, err := e.q.Query(ctx, `SELECT a.name, av.harness_name, coalesce(hv.version,''), coalesce(hv.contract_ok_at IS NOT NULL, false), pr.name, av.model, av.skills, coalesce(av.model_family,''), `+OfferedModelsSQL+`
		FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id JOIN ao.providers pr ON pr.id=av.provider_id
		LEFT JOIN ao.harness_versions hv ON hv.name=av.harness_name AND hv.is_current WHERE a.name = ANY($1) ORDER BY a.name`, names)
	if err != nil {
		return nil, nil, err
	}
	agents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (environment.AgentRole, error) {
		var a environment.AgentRole
		var family string
		var offered []string
		err := row.Scan(&a.Name, &a.Harness, &a.HarnessVersion, &a.Proven, &a.Provider, &a.Model, &a.Skills, &family, &offered)
		a.Model = dagents.Effective(a.Model, family, offered)
		return a, err
	})
	return nodes, agents, err
}

func (e environmentRepo) Save(ctx context.Context, by int64, name string, base int, ch environment.Change) (int, error) {
	q, err := repos(e).writer()
	if err != nil {
		return 0, err
	}
	// The environment row is locked alone, and the current version read in the next statement: after waiting for another save's lock, that statement sees the version it
	// made (a join under FOR UPDATE would re-check the new row against the old version and find nothing).
	var envID int64
	if err := q.QueryRow(ctx, `SELECT id FROM ao.envs WHERE name=$1 FOR UPDATE`, name).Scan(&envID); errors.Is(err, pgx.ErrNoRows) {
		return 0, contract.Refuse(404, "There is no environment %q.", name)
	} else if err != nil {
		return 0, err
	}
	var current int
	if err := q.QueryRow(ctx, `SELECT ev.version FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.id=$1`, envID).Scan(&current); err != nil {
		return 0, fmt.Errorf("the environment %s has no saved version: %w", name, err)
	}
	if base != current {
		return 0, contract.Refuse(409, "Not saved: version %d was saved meanwhile. Reload to see it, then make your change again.", current)
	}
	return NewEnvVersion(ctx, q, envID, by, envChangeOf(ch))
}

// envChangeOf is the form's change as NewEnvVersion writes it: every field the form shows is set; the image only with a pin, whose digest and labels come with it.
func envChangeOf(ch environment.Change) EnvChange {
	egress, _ := json.Marshal(nonNil(ch.Egress))
	files, _ := json.Marshal(nonNil(ch.Files))
	slots := ch.Slots
	if slots == nil {
		slots = map[string]environment.SlotAnswer{}
	}
	browser := ch.Browser
	out := EnvChange{Egress: egress, Secrets: files, MCP: nonNil(ch.Extra), Skills: nonNil(ch.Skills), Slots: slots, ReplaceSlots: true, Memory: &ch.Limits.Memory,
		CPUs: &ch.Limits.CPUs, Pids: &ch.Limits.Pids, StateMB: &ch.Limits.StateMB, Dangerous: &ch.Dangerous, Note: ch.Note,
		CacheFolders: nonNil(ch.CacheFolders), CacheCommand: &ch.CacheCommand}
	if p := ch.Pin; p != nil {
		out.Image, out.Digest = &p.Ref, &p.Digest
		if len(p.Tools) > 0 {
			out.Tools = p.Tools
		}
		browser = browser || p.Browser
	}
	out.Browser = &browser
	return out
}

// nonNil is an empty list for nil: none is a change, never "copy the previous list".
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (e environmentRepo) PlanInputs(ctx context.Context, project, node string) (environment.Inputs, error) {
	return PlanInputs(ctx, e.q, WouldBePlanKey(project, node))
}

func (e environmentRepo) CardLessPlanInputs(ctx context.Context, project, agent, mode string) (environment.Inputs, error) {
	return PlanInputs(ctx, e.q, CardLessPlanKey(project, agent, mode))
}

func (e environmentRepo) Recorded(ctx context.Context, run int64) (environment.Recorded, error) {
	var r environment.Recorded
	if err := e.q.QueryRow(ctx, `SELECT coalesce(p.slug,''), r.ended_at IS NOT NULL, r.log_deleted_at IS NOT NULL FROM ao.runs r LEFT JOIN ao.projects p ON p.id=r.project_id WHERE r.id=$1`, run).Scan(&r.Project, &r.Ended, &r.LogDeleted); errors.Is(err, pgx.ErrNoRows) {
		return r, contract.Refuse(404, "There is no run R-%d.", run)
	} else if err != nil {
		return r, err
	}
	p, n, ok, err := RecordedPlan(ctx, e.q, run)
	if err != nil {
		return r, err
	}
	if r.EnvVersion = n; ok {
		r.Plan = &p
	}
	got, ok, err := RecordedReceived(ctx, e.q, run)
	if err != nil {
		return r, err
	}
	if ok {
		r.Received = &got
	}
	return r, nil
}
