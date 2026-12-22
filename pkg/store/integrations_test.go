package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations/memfake"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The Postgres store passes the same cases as memfake.
func TestIntegrationsContract(t *testing.T) {
	ctx := context.Background()
	memfake.RunContract(t, func(t *testing.T) memfake.Backend {
		pool, err := store.Open(ctx, dbtest.New(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		var actor int64
		if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','contract') RETURNING id`).Scan(&actor); err != nil {
			t.Fatal(err)
		}
		put := func(t *testing.T, name, raw string) {
			if _, err := pool.Exec(ctx, `INSERT INTO ao.settings(key,value) VALUES ($1,$2::jsonb) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`, name, raw); err != nil {
				t.Fatal(err)
			}
		}
		var system int64
		if err := pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system' AND kind='system'`).Scan(&system); err != nil {
			if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','system') RETURNING id`).Scan(&system); err != nil {
				t.Fatal(err)
			}
		}
		return memfake.Backend{UoW: store.UnitOfWork{DB: pool}, Actor: actor, PutSetting: put, PutProject: putProject(pool), PutSystem: putSystem(pool), Use: useCredential(pool),
			System: system, PutServer: putServer(pool), UseServer: useServer(pool), PutEnvTools: putEnvTools(pool), PutAgentVersion: putAgentVersion(pool, actor), PutHarness: putHarness(pool),
			PutConnector: func(t *testing.T, slug, conn string, cfg map[string]any) {
				b, _ := json.Marshal(cfg)
				if _, err := pool.Exec(ctx, `UPDATE ao.projects SET connector=$2, connector_config=$3::jsonb WHERE slug=$1`, slug, conn, string(b)); err != nil {
					t.Fatal(err)
				}
			},
			PutSkillList: putSkillList(pool, actor), PutWorkflow: putWorkflow(pool, actor), PutAgentRole: putAgentRole(pool, actor)}
	})
}

// putProject adds a project with its own workflow copy and environment (dbtest.Project), once per slug.
func putProject(pool *pgxpool.Pool) func(t *testing.T, slug string) integrations.Scope {
	return func(t *testing.T, slug string) integrations.Scope {
		ctx := context.Background()
		var id int64
		if pool.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug=$1`, slug).Scan(&id) == nil {
			return integrations.Scope{ProjectID: id, Project: slug}
		}
		if _, err := pool.Exec(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') ON CONFLICT DO NOTHING`); err != nil {
			t.Fatal(err)
		}
		id = dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ($1,upper($1),'x',(SELECT id FROM ao.workflows WHERE slug='w')) RETURNING id`, slug)
		return integrations.Scope{ProjectID: id, Project: slug}
	}
}

// putSystem is the system project (kind system) with its workflow copy and environment; the one the database has when it has one (there is one system project at most).
func putSystem(pool *pgxpool.Pool) func(t *testing.T, slug string) integrations.Scope {
	return func(t *testing.T, slug string) integrations.Scope {
		ctx := context.Background()
		var sc integrations.Scope
		if pool.QueryRow(ctx, `SELECT id, slug FROM ao.projects WHERE kind='system'`).Scan(&sc.ProjectID, &sc.Project) == nil {
			return sc
		}
		if _, err := pool.Exec(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') ON CONFLICT DO NOTHING`); err != nil {
			t.Fatal(err)
		}
		id := dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id,active) VALUES ($1,upper($1),'system',(SELECT id FROM ao.workflows WHERE slug='w'),false) RETURNING id`, slug)
		return integrations.Scope{ProjectID: id, Project: slug}
	}
}

// putWorkflow makes a new current version of the project's workflow whose graph holds the nodes as agent nodes.
func putWorkflow(pool *pgxpool.Pool, by int64) func(t *testing.T, slug string, nodes []environment.WorkflowNode) {
	return func(t *testing.T, slug string, nodes []environment.WorkflowNode) {
		putProject(pool)(t, slug)
		type cfg struct {
			Name  string   `json:"name"`
			Agent string   `json:"agent"`
			Mode  string   `json:"mode"`
			MCP   []string `json:"mcp"`
		}
		type node struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			Cfg  cfg    `json:"cfg"`
		}
		g := struct {
			Nodes []node `json:"nodes"`
		}{}
		for _, n := range nodes {
			g.Nodes = append(g.Nodes, node{n.ID, "agent", cfg{n.Name, n.Agent, n.Mode, n.Slots}})
		}
		raw, _ := json.Marshal(g)
		if _, err := pool.Exec(context.Background(), `WITH w AS (SELECT p.workflow_id AS id FROM ao.projects p WHERE p.slug=$1),
			v AS (INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,created_by) SELECT w.id, (SELECT coalesce(max(version),0)+1 FROM ao.workflow_versions WHERE workflow_id=w.id), $2::jsonb, md5($4), $3 FROM w RETURNING id, workflow_id)
			UPDATE ao.workflows SET current_version_id=v.id FROM v WHERE ao.workflows.id=v.workflow_id`, slug, string(raw), by, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
}

// putAgentRole gives the agent (made when missing) a current version on the role's harness (installed as the current version), provider (made with the model) and skills.
func putAgentRole(pool *pgxpool.Pool, by int64) func(t *testing.T, a environment.AgentRole) {
	return func(t *testing.T, a environment.AgentRole) {
		ctx := context.Background()
		putHarness(pool)(t, integrations.Harness{Name: a.Harness, Version: a.HarnessVersion, Auth: []integrations.AuthKind{integrations.AuthNone}, Proven: a.Proven})
		var prov int64
		if err := pool.QueryRow(ctx, `INSERT INTO ao.providers(name,wire,base_url,auth) VALUES ($1,'openai','https://example.test/v1','none') ON CONFLICT (name) WHERE removed_at IS NULL DO UPDATE SET name=EXCLUDED.name RETURNING id`, a.Provider).Scan(&prov); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO ao.provider_models(provider_id, model) VALUES ($1,$2) ON CONFLICT DO NOTHING`, prov, a.Model); err != nil {
			t.Fatal(err)
		}
		putAgentVersion(pool, by)(t, prov, a.Model, a.Name)
		if _, err := pool.Exec(ctx, `UPDATE ao.agent_versions SET skills=$2, harness_name=$3 WHERE id=(SELECT max(av.id) FROM ao.agent_versions av JOIN ao.agents a ON a.id=av.agent_id WHERE a.name=$1)`, a.Name, nonNil(a.Skills), a.Harness); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE ao.agents a SET current_version_id=(SELECT max(id) FROM ao.agent_versions WHERE agent_id=a.id) WHERE a.name=$1`, a.Name); err != nil {
			t.Fatal(err)
		}
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// putAgentVersion gives the agent (made with its actor when missing) a version on the provider's model, the smallest row ao.agent_versions takes.
func putAgentVersion(pool *pgxpool.Pool, by int64) func(t *testing.T, providerID int64, model, agent string) {
	return func(t *testing.T, providerID int64, model, agent string) {
		ctx := context.Background()
		var id int64
		if pool.QueryRow(ctx, `SELECT id FROM ao.agents WHERE name=$1`, agent).Scan(&id) != nil {
			if err := pool.QueryRow(ctx, `WITH a AS (INSERT INTO ao.actors(kind,name) VALUES ('agent',$1) RETURNING id) INSERT INTO ao.agents(id,name,move_role) SELECT id,$1,'engineer' FROM a RETURNING id`, agent).Scan(&id); err != nil {
				t.Fatal(err)
			}
		}
		var vid int64
		if err := pool.QueryRow(ctx, `INSERT INTO ao.agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,effort,harness_name,created_by,permissions)
			VALUES ($1,(SELECT coalesce(max(version),0)+1 FROM ao.agent_versions WHERE agent_id=$1),'work','sha',$2,$3,'low','fake',$4,'{}') RETURNING id`, id, providerID, model, by).Scan(&vid); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE ao.agents SET current_version_id=$2 WHERE id=$1`, id, vid); err != nil { // the version a Config save makes current: what a Remove moves
			t.Fatal(err)
		}
	}
}

// putSkillList sets the skills of the agent's current version (a new version on a provider of its own, made when missing) or of the project (putProject's, made when missing).
func putSkillList(pool *pgxpool.Pool, by int64) func(t *testing.T, kind integrations.UseKind, name string, skills []string) {
	return func(t *testing.T, kind integrations.UseKind, name string, skills []string) {
		ctx := context.Background()
		if skills == nil {
			skills = []string{}
		}
		if kind == integrations.UseProject {
			p := putProject(pool)(t, name)
			dbtest.ProjectSkills(t, ctx, pool, p.Project, skills...)
			return
		}
		var prov int64
		if err := pool.QueryRow(ctx, `INSERT INTO ao.providers(name,wire,base_url,auth) VALUES ('skills-'||$1,'openai','https://example.test/v1','none') ON CONFLICT (name) WHERE removed_at IS NULL DO UPDATE SET name=EXCLUDED.name RETURNING id`, name).Scan(&prov); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO ao.provider_models(provider_id, model) VALUES ($1,'m') ON CONFLICT DO NOTHING`, prov); err != nil {
			t.Fatal(err)
		}
		putAgentVersion(pool, by)(t, prov, "m", name)
		if _, err := pool.Exec(ctx, `UPDATE ao.agent_versions SET skills=$2 WHERE id=(SELECT max(av.id) FROM ao.agent_versions av JOIN ao.agents a ON a.id=av.agent_id WHERE a.name=$1)`, name, skills); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE ao.agents a SET current_version_id=(SELECT max(id) FROM ao.agent_versions WHERE agent_id=a.id) WHERE a.name=$1`, name); err != nil {
			t.Fatal(err)
		}
	}
}

// putHarness installs a current harness version with that manifest auth, proven (contract_ok_at) or not.
func putHarness(pool *pgxpool.Pool) func(t *testing.T, h integrations.Harness) {
	return func(t *testing.T, h integrations.Harness) {
		ctx := context.Background()
		auth, _ := json.Marshal(h.Auth)
		if _, err := pool.Exec(ctx, `UPDATE ao.harness_versions SET is_current=false WHERE name=$1`, h.Name); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO ao.harness_versions(name,version,path,tree_sha256,manifest,is_current,contract_ok_at) VALUES ($1,$2,'/x','sha',jsonb_build_object('name',$1::text,'auth',$3::jsonb),true,CASE WHEN $4 THEN now() END)`,
			h.Name, h.Version, string(auth), h.Proven); err != nil {
			t.Fatal(err)
		}
	}
}

// useCredential makes a row of the table of that kind name the credential: a provider, an MCP server, a project's connector config, an environment's current version.
func useCredential(pool *pgxpool.Pool) func(t *testing.T, c integrations.Credential, kind integrations.UseKind, p integrations.Scope) {
	return func(t *testing.T, c integrations.Credential, kind integrations.UseKind, p integrations.Scope) {
		ctx := context.Background()
		var sql string
		var args []any
		switch kind {
		case integrations.UseProvider:
			sql, args = `INSERT INTO ao.providers(name,wire,base_url,auth,secret_ref_id) VALUES ('prov-'||$2,'openai','https://example.test/v1','bearer',$1)`, []any{c.ID, fmt.Sprint(c.ID)}
		case integrations.UseToolServer:
			sql, args = `INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy,rw_secret_ref_id) VALUES ('srv-'||$2,'http','http://example.test/mcp','no_writes',$1)`, []any{c.ID, fmt.Sprint(c.ID)}
		case integrations.UseConnector:
			sql, args = `UPDATE ao.projects SET connector_config=jsonb_build_object('secrets', jsonb_build_object('TOKEN', $2::text)) WHERE id=$1`, []any{p.ProjectID, c.Name}
		case integrations.UseEnvFile:
			sql, args = `UPDATE ao.env_versions SET secrets=jsonb_build_array(jsonb_build_object('secret_ref_id',$2::bigint,'file_name','f','in_ro',false)) WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=$1)`, []any{p.ProjectID, c.ID}
		default:
			t.Fatalf("no table for use %s", kind)
		}
		if tag, err := pool.Exec(ctx, sql, args...); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("use %s: %v (%d rows)", kind, err, tag.RowsAffected())
		}
	}
}

// putServer inserts a server row as the seed's mcp.json does: written by no person, its agent made when it names one.
func putServer(pool *pgxpool.Pool) func(t *testing.T, s integrations.ToolServer) integrations.ToolServer {
	return func(t *testing.T, s integrations.ToolServer) integrations.ToolServer {
		ctx := context.Background()
		if s.OwnerAgent != "" {
			if _, err := pool.Exec(ctx, `WITH a AS (INSERT INTO ao.actors(kind,name) VALUES ('agent',$1) RETURNING id) INSERT INTO ao.agents(id,name,move_role) SELECT id,$1,'engineer' FROM a`, s.OwnerAgent); err != nil {
				t.Fatal(err)
			}
		}
		var url, cmd any
		if s.Transport == integrations.TransportHTTP {
			url = s.URL
		} else {
			cmd = s.Command
		}
		if err := pool.QueryRow(ctx, `INSERT INTO ao.mcp_servers(name,transport,url,command,ro_strategy,all_runs,agent_id) VALUES ($1,$2,$3,$4,'gateway_allowlist',$5,(SELECT id FROM ao.agents WHERE name=nullif($6,''))) RETURNING id`,
			s.Name, s.Transport, url, cmd, s.AllRuns, s.OwnerAgent).Scan(&s.ID); err != nil {
			t.Fatal(err)
		}
		return s
	}
}

// useServer makes project p's environment list the server, or its slot (named as the server) name it.
func useServer(pool *pgxpool.Pool) func(t *testing.T, s integrations.ToolServer, kind integrations.UseKind, p integrations.Scope) {
	return func(t *testing.T, s integrations.ToolServer, kind integrations.UseKind, p integrations.Scope) {
		sql := `UPDATE ao.env_versions SET mcp_server_ids=mcp_server_ids || $2::bigint WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=$1)`
		args := []any{p.ProjectID, s.ID}
		if kind == integrations.UseSlot {
			sql, args = `UPDATE ao.env_versions SET slots = slots || jsonb_build_object($2::text, $3::bigint) WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=$1)`, []any{p.ProjectID, s.Name, s.ID}
		}
		if tag, err := pool.Exec(context.Background(), sql, args...); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("use %s: %v (%d rows)", kind, err, tag.RowsAffected())
		}
	}
}

func putEnvTools(pool *pgxpool.Pool) func(t *testing.T, p integrations.Scope, tools []string) {
	return func(t *testing.T, p integrations.Scope, tools []string) {
		raw, _ := json.Marshal(tools)
		if tag, err := pool.Exec(context.Background(), `UPDATE ao.env_versions SET tools=$2::jsonb WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=$1)`, p.ProjectID, string(raw)); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("env tools: %v", err)
		}
	}
}

// store.Get reads on a pool by config.Get's rule.
func TestGetOnAPool(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `DELETE FROM ao.settings WHERE key=$1`, config.SkillsRepo.Name); err != nil {
		t.Fatal(err)
	}
	if v, err := store.Get(ctx, pool, config.SkillsRepo); err != nil || v != "" {
		t.Fatalf("missing skills_repo: %q %v", v, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.settings(key,value) VALUES ($1,'42'::jsonb)`, config.SkillsRepo.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, pool, config.SkillsRepo); err == nil {
		t.Fatal("a number read as a string")
	}
}

// integrations.HistoryKinds is exactly the CHECK of ao.history.kind: each kind is accepted by the table (inserted and rolled back), and the
// constraint names no kind the list lacks.
func TestHistoryKindsAreTheTableCheck(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var actor int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','kinds') RETURNING id`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	for _, k := range integrations.HistoryKinds {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary) VALUES ($1,$2,'kinds.check','kinds')`, actor, k); err != nil {
			t.Errorf("the table refuses kind %q of HistoryKinds: %v", k, err)
		}
		tx.Rollback(ctx)
	}
	var def string
	if err := pool.QueryRow(ctx, `SELECT pg_get_constraintdef(c.oid) FROM pg_constraint c WHERE c.conrelid='ao.history'::regclass AND c.contype='c' AND pg_get_constraintdef(c.oid) LIKE '%kind%'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	var inCheck []string
	for _, m := range regexp.MustCompile(`'([a-z_]+)'`).FindAllStringSubmatch(def, -1) {
		inCheck = append(inCheck, m[1])
	}
	want := slices.Clone(integrations.HistoryKinds)
	slices.Sort(want)
	slices.Sort(inCheck)
	if !slices.Equal(want, inCheck) {
		t.Fatalf("HistoryKinds %v, the table's CHECK %v (%s)", want, inCheck, def)
	}
}
