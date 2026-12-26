package store_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	dom "agent_orchestrator/pkg/domain/agents"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/agents"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// agentDB is a database with a bearer provider offering two models, a second provider with one, a proven harness and an unproven one, the agent "eng" at version 1, and the project "p".
func agentDB(t *testing.T) (*pgxpool.Pool, int64) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	x := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var by int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id`).Scan(&by)
	x(`INSERT INTO ao.providers(name,wire,base_url,auth) VALUES ('p1','openai','http://x','bearer'),('p2','openai','http://y','bearer')`)
	x(`INSERT INTO ao.provider_models(provider_id,model) SELECT id,m FROM ao.providers, unnest(ARRAY['m1','m2']) m WHERE name='p1'`)
	x(`INSERT INTO ao.provider_models(provider_id,model) SELECT id,'other' FROM ao.providers WHERE name='p2'`)
	dbtest.Harness(t, ctx, pool, "pi", "1", `["bearer","none"]`, true)
	dbtest.Harness(t, ctx, pool, "raw", "1", `["bearer"]`, false)
	dbtest.AgentVersion(t, ctx, pool, "eng", "p1", "m1", by)
	x(`UPDATE ao.agent_versions SET harness_name='pi' WHERE agent_id=(SELECT id FROM ao.agents WHERE name='eng')`)
	x(`UPDATE ao.agents SET current_version_id=(SELECT id FROM ao.agent_versions WHERE agent_id=agents.id) WHERE name='eng'`)
	var wf int64
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, wf)
	return pool, by
}

func wantRefusal(t *testing.T, err error, code int, words string) {
	t.Helper()
	var rf contract.Refusal
	if !errors.As(err, &rf) || rf.Code != code || !strings.Contains(rf.Text, words) {
		t.Fatalf("want a %d refusal with %q, got %v", code, words, err)
	}
}

func TestAgentsServiceOnPostgres(t *testing.T) {
	ctx := context.Background()
	pool, by := agentDB(t)
	s := &agents.Service{UoW: store.AgentUnit{DB: pool}}
	actor := contract.ActorID(by)

	n, err := s.SaveInstructions(ctx, actor, "eng", "Work well.\r\n")
	if err != nil || n != 2 {
		t.Fatalf("version %d, %v", n, err)
	}
	_, err = s.SaveInstructions(ctx, actor, "eng", "Work well.")
	wantRefusal(t, err, 422, "Nothing changed: these are the instructions of version 2.")
	_, err = s.SaveInstructions(ctx, actor, "ghost", "x")
	wantRefusal(t, err, 404, `There is no agent "ghost".`)

	in := agents.Config{Provider: "p1", Model: "m2", Effort: "high", Harness: "pi", MaxTurns: "30", Skills: ptr("a b")}
	if n, err = s.SaveConfig(ctx, actor, "eng", in); err != nil || n != 3 {
		t.Fatalf("version %d, %v", n, err)
	}
	v, vs, err := s.Agent(ctx, "eng")
	if err != nil || v.Version != 3 || v.Model != "m2" || v.MaxTurns != 30 || v.Instructions != "Work well." || strings.Join(v.Skills, ",") != "a,b" || len(vs) != 3 || vs[0].Who != "boss" {
		t.Fatalf("current %+v versions %+v %v", v, vs, err)
	}
	in.MaxTurns, in.Model = "", "m1"
	if _, err = s.SaveConfig(ctx, actor, "eng", in); err != nil {
		t.Fatal(err)
	}
	if v, _, _ = s.Agent(ctx, "eng"); v.MaxTurns != 0 || v.Version != 4 {
		t.Fatalf("an empty max turns is no cap: %+v", v)
	}

	bad := func(edit func(*agents.Config), code int, words string) {
		t.Helper()
		c := in
		edit(&c)
		_, err := s.SaveConfig(ctx, actor, "eng", c)
		wantRefusal(t, err, code, words)
	}
	bad(func(c *agents.Config) { c.Provider = "zz" }, 422, `Provider "zz" does not exist.`)
	bad(func(c *agents.Config) { c.Model = "other" }, 422, `has no enabled model "other"`)
	bad(func(c *agents.Config) { c.SubagentModel = "other" }, 422, "It belongs to p2.")
	bad(func(c *agents.Config) { c.Harness = "raw" }, 422, "has not passed its contract test")
	bad(func(c *agents.Config) { c.Harness = "gone" }, 422, `"gone" is not installed`)
	bad(func(c *agents.Config) { c.Effort = "x" }, 422, "Effort must be")
	pool.Exec(ctx, `UPDATE ao.providers SET enabled=false WHERE name='p2'`)
	ch, err := s.Choose(ctx, "p1", "raw", true)
	if err != nil || len(ch.Providers) != 1 || strings.Join(ch.Models, ",") != "m1,m2" || len(ch.Harnesses) != 1 || ch.Harnesses[0].Name != "pi" || !ch.Harnesses[0].On {
		t.Fatalf("%+v %v", ch, err)
	}

	var rows int
	var before, after string
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='agent.saved' AND actor_id=$1 AND kind='config'`, by).Scan(&rows)
	pool.QueryRow(ctx, `SELECT before::text, after::text FROM ao.history WHERE action='agent.saved' ORDER BY id DESC LIMIT 1`).Scan(&before, &after)
	if rows != 3 || !strings.Contains(before, `"model": "m2"`) || !strings.Contains(after, `"model": "m1"`) {
		t.Fatalf("history rows %d before %s after %s", rows, before, after)
	}
}

func TestInstructionVersionsOnPostgres(t *testing.T) {
	ctx := context.Background()
	pool, by := agentDB(t)
	s := &agents.Service{UoW: store.AgentUnit{DB: pool}}
	actor := contract.ActorID(by)
	if n, err := s.SaveCommon(ctx, actor, "Be kind."); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if n, err := s.SaveProject(ctx, actor, "p", "Use Go."); err != nil || n != 1 {
		t.Fatalf("a project's numbering is its own: %d %v", n, err)
	}
	if n, err := s.SaveCommon(ctx, actor, "Be kind and brief."); err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	_, err := s.SaveCommon(ctx, actor, "Be kind and brief.")
	wantRefusal(t, err, 422, "Nothing changed: this is version 2.")
	_, err = s.SaveCommon(ctx, actor, "  ")
	wantRefusal(t, err, 422, "cannot be empty")
	_, err = s.SaveProject(ctx, actor, "nope", "x")
	wantRefusal(t, err, 404, "There is no project")
	pool.Exec(ctx, `UPDATE ao.projects SET archived_at=now() WHERE slug='p'`)
	_, err = s.SaveProject(ctx, actor, "p", "x")
	wantRefusal(t, err, 404, "There is no project")
	c, err := s.Common(ctx)
	if err != nil || c.Text != "Be kind and brief." || c.Version != 2 || len(c.Versions) != 2 || c.Versions[0].Who != "boss" || c.Versions[0].Note != "setup page" {
		t.Fatalf("%+v %v", c, err)
	}
	var proj *int64
	var summary string
	if err := pool.QueryRow(ctx, `SELECT project_id, summary FROM ao.history WHERE action='instructions.saved' AND summary LIKE 'project%'`).Scan(&proj, &summary); err != nil || proj == nil || summary != "project instructions of p saved (version 1)" {
		t.Fatalf("%v %v %q", err, proj, summary)
	}
}

func TestAgentReadsCannotWrite(t *testing.T) {
	pool, _ := agentDB(t)
	r := store.AgentUnit{DB: pool}.Read()
	if err := r.Instructions().Lock(context.Background()); !errors.Is(err, integrations.ErrReadOnly) {
		t.Fatalf("%v", err)
	}
	if err := r.Instructions().Add(context.Background(), nil, 1, "x", "n", 1); !errors.Is(err, integrations.ErrReadOnly) {
		t.Fatalf("%v", err)
	}
	if err := r.Agents().Save(context.Background(), dom.Version{}, 1); !errors.Is(err, integrations.ErrReadOnly) {
		t.Fatalf("%v", err)
	}
}

func TestInstructionNoteComesFromTheCaller(t *testing.T) {
	ctx := context.Background()
	pool, by := agentDB(t)
	u := store.AgentUnit{DB: pool}
	if err := u.Do(ctx, func(ctx context.Context, r dom.Repos) error {
		return r.Instructions().Add(ctx, nil, 1, "Be kind.", "deputy owner", by)
	}); err != nil {
		t.Fatal(err)
	}
	c, err := (&agents.Service{UoW: u}).Common(ctx)
	if err != nil || len(c.Versions) != 1 || c.Versions[0].Note != "deputy owner" {
		t.Fatalf("%+v %v", c, err)
	}
}

// Create inserts the actor, the agent and its version 1 in one unit: the agent is current at once, listed, and the same name is refused by the service, by an archived row and by another actor.
func TestAnAgentIsCreatedWithItsFirstVersionOnPostgres(t *testing.T) {
	ctx := context.Background()
	pool, by := agentDB(t)
	s := &agents.Service{UoW: store.AgentUnit{DB: pool}}
	actor := contract.ActorID(by)
	pool.Exec(ctx, `UPDATE ao.agents SET move_role='engineer', role_summary='Builds' WHERE name='eng'`)

	n, err := s.Create(ctx, actor, agents.NewAgent{Name: "writer", RoleSummary: "Writes", MoveRole: "engineer", Provider: "p1", Model: "m2", Harness: "pi", Instructions: "Write."})
	if err != nil || n != 1 {
		t.Fatalf("version %d, %v", n, err)
	}
	v, vs, err := s.Agent(ctx, "writer")
	if err != nil || v.Version != 1 || v.Model != "m2" || v.Provider != "p1" || v.Harness != "pi" || v.Instructions != "Write." || v.Permissions.Fields["description"] != "ro" || len(vs) != 1 || vs[0].Who != "boss" {
		t.Fatalf("current %+v versions %+v %v", v, vs, err)
	}
	var kind, role, summary string
	pool.QueryRow(ctx, `SELECT ac.kind, a.move_role, a.role_summary FROM ao.agents a JOIN ao.actors ac ON ac.id=a.id WHERE a.name='writer'`).Scan(&kind, &role, &summary)
	if kind != "agent" || role != "engineer" || summary != "Writes" {
		t.Fatalf("actor %q role %q summary %q", kind, role, summary)
	}
	if n, err = s.Create(ctx, actor, agents.NewAgent{Name: "writer-copy", CopyOf: "writer"}); err != nil || n != 1 {
		t.Fatalf("copy: %d %v", n, err)
	}
	if c, _, err := s.Agent(ctx, "writer-copy"); err != nil || c.Model != "m2" || c.Instructions != "Write." || c.Note != "copy of writer" {
		t.Fatalf("copy %+v %v", c, err)
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 3 || list[0].Name != "eng" || list[2].Name != "writer-copy" || list[2].MoveRole != "engineer" || list[2].Harness != "pi" {
		t.Fatalf("list %+v %v", list, err)
	}
	roles, err := s.MoveRoles(ctx)
	if err != nil || strings.Join(roles, ",") != "engineer" {
		t.Fatalf("roles %v %v", roles, err)
	}
	var rows int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='agent.created' AND actor_id=$1`, by).Scan(&rows)
	if rows != 2 {
		t.Fatalf("history rows %d", rows)
	}

	_, err = s.Create(ctx, actor, agents.NewAgent{Name: "writer", Provider: "p1", Model: "m1", Harness: "pi", Instructions: "x"})
	wantRefusal(t, err, 422, "already an agent")
	_, err = s.Create(ctx, actor, agents.NewAgent{Name: "boss", Provider: "p1", Model: "m1", Harness: "pi", Instructions: "x"})
	wantRefusal(t, err, 422, "not an agent")
	pool.Exec(ctx, `UPDATE ao.agents SET archived_at=now() WHERE name='writer-copy'`)
	_, err = s.Create(ctx, actor, agents.NewAgent{Name: "writer-copy", Provider: "p1", Model: "m1", Harness: "pi", Instructions: "x"})
	wantRefusal(t, err, 422, "archived")
	_, err = s.Create(ctx, actor, agents.NewAgent{Name: "bad-model", Provider: "p1", Model: "other", Harness: "pi", Instructions: "x"})
	wantRefusal(t, err, 422, `no enabled model "other"`)
	var left int // a refused create leaves no actor behind
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.actors WHERE name='bad-model'`).Scan(&left)
	if left != 0 {
		t.Fatalf("a refused create left %d actors", left)
	}
}

// The Config form's harness picker offers what the save rule accepts: a harness whose manifest lists no sign-in kind works with every provider there is.
func TestTheHarnessPickerFollowsTheSaveRule(t *testing.T) {
	ctx := context.Background()
	pool, _ := agentDB(t)
	dbtest.Harness(t, ctx, pool, "any", "1", `[]`, true)
	dbtest.Harness(t, ctx, pool, "other", "1", `["anthropic_key"]`, true)
	for provider, want := range map[string]string{"p1": "any=true other=false pi=true", "gone": "any=false other=false pi=false"} {
		hs, err := (store.AgentUnit{DB: pool}).Read().Agents().ProvenHarnesses(ctx, provider)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, h := range hs {
			got = append(got, fmt.Sprintf("%s=%v", h.Name, h.Works))
		}
		if strings.Join(got, " ") != want {
			t.Errorf("provider %s: %v, want %s", provider, got, want)
		}
	}
}

// The pick that follows the provider prefers a harness that names its sign-in kind over one that accepts any, whatever their names.
func TestTheFollowingPickPrefersAHarnessThatNamesTheKind(t *testing.T) {
	ctx := context.Background()
	pool, _ := agentDB(t)
	dbtest.Harness(t, ctx, pool, "any", "1", `[]`, true)
	hs, err := (store.AgentUnit{DB: pool}).Read().Agents().ProvenHarnesses(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range dom.PickHarness(hs, "gone", true) {
		if h.On != (h.Name == "pi") {
			t.Errorf("%s picked=%v, want pi", h.Name, h.On)
		}
	}
}
