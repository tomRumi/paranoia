package store_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	dom "agent_orchestrator/pkg/domain/projects"
	svc "agent_orchestrator/pkg/service/projects"
	"agent_orchestrator/pkg/service/projects/memfake"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/pkg/wfbind"
)

// The Settings service on Postgres: the same rows, history rows and refusals the memfake gives (pkg/service/projects tests), the goals version in the saver's name, and the unit's rollback.
func TestProjectSettingsServiceOnPostgres(t *testing.T) {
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
	var wf int64
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	for _, slug := range []string{"p", "q"} {
		dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ($1,$2,'x',$3) RETURNING id`, slug, strings.ToUpper(slug), wf)
	}
	x(`INSERT INTO ao.secret_refs(name,bao_path,bao_field,kind) VALUES ('p-user','projects/p/wp','user','tool'), ('q-user','projects/q/wp','user','tool'), ('p-key','projects/p/k','value','provider_key')`)
	cn := &memfake.Connectors{List: []integrations.InstalledConnector{{Name: "wp-like", Verbs: []string{"manifest"}, ConfigKeys: []string{"site_url"}}}}
	pb := wfbind.ProjectBinder{DB: pool}
	s := &svc.Service{UoW: pb.Unit(), Connectors: cn}
	actor := contract.ActorID(by)
	form := func(goals string) dom.Settings {
		return dom.Settings{Goals: goals, MaxAgents: 2, WIPLimit: 4, ReviewRounds: "3"}
	}
	pick := func(f dom.Settings, name string, cfg map[string]string) dom.Settings {
		f.Connector, f.Config = &dom.Pick{Name: name}, cfg
		return f
	}
	count := func(sql string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	hist := func() int { return count(`SELECT count(*) FROM ao.history WHERE action LIKE 'project.%'`) }

	// a missing or empty slug is a 404 refusal before any write; no actor, no write
	for _, slug := range []string{"", "nope"} {
		projRefusal(t, s.SaveSettings(ctx, actor, slug, form("g"), "its settings"), 404, "There is no project")
	}
	if err := s.SaveSettings(ctx, 0, "p", form("g"), "its settings"); err == nil {
		t.Fatal("no actor accepted")
	}
	if hist() != 0 || count(`SELECT count(*) FROM ao.goals_versions`) != 0 {
		t.Fatal("a refused save left rows")
	}

	if err := s.SaveSettings(ctx, actor, "p", form("  ship it "), "its settings"); err != nil {
		t.Fatal(err)
	}
	p, vs, err := s.Page(ctx, "p")
	if err != nil || p.Goals != "ship it" || p.MaxAgents != 2 || p.WIPLimit != 4 || p.ReviewRounds == nil || *p.ReviewRounds != 3 || string(p.Evidence) != `{"kind": ""}` || len(vs) != 1 || vs[0].Who != "boss" {
		t.Fatalf("saved: %+v %+v %v", p, vs, err)
	}
	if hist() != 1 || count(`SELECT count(*) FROM ao.history WHERE action='project.settings' AND actor_id=$1 AND project_id=$2 AND summary LIKE 'saved the settings of p (goals %'`, by, p.ID) != 1 {
		t.Fatal("the settings row")
	}

	// the connector fence and the secrets of this project only, on Postgres too: a refused save changes nothing
	if err := s.SaveSettings(ctx, actor, "p", pick(form("ship it"), "wp-like", nil), "its settings"); err != nil {
		t.Fatal(err)
	}
	for secret, want := range map[string]string{"q-user": "is not this project's", "p-key": "takes a tool credential", "ghost": "no secret named"} {
		projRefusal(t, s.SaveSettings(ctx, actor, "p", pick(form("other goals"), "wp-like", map[string]string{"secrets": "U=" + secret}), "its settings"), 422, want)
	}
	projRefusal(t, s.SaveSettings(ctx, actor, "p", pick(form("other goals"), "wp-like", map[string]string{"site_url": "$(id)"}), "its settings"), 422, "looks like a path or a command")
	if got, _, _ := s.Page(ctx, "p"); got.Goals != "ship it" || string(got.Config) != `{}` {
		t.Fatalf("a refused save changed the project: %+v", got)
	}
	if err := s.SaveSettings(ctx, actor, "p", pick(form("ship it"), "wp-like", map[string]string{"secrets": "U=p-user", "site_url": "https://x.example.test"}), "its settings"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.Page(ctx, "p"); string(got.Config) != `{"secrets": {"U": "p-user"}, "site_url": "https://x.example.test"}` {
		t.Fatalf("config: %s", got.Config)
	}
	if count(`SELECT count(*) FROM ao.history WHERE action='project.connector' AND project_id=$1 AND after->'config'->'secrets'->>'U'='p-user' AND before->>'connector'='wp-like'`, p.ID) != 1 {
		t.Fatal("the connector row keeps before and after")
	}

	// the connector changed while the broker answered
	cn.Hook = func() {
		x(`UPDATE ao.projects SET connector_config='{"site_url":"https://y.example.test"}' WHERE slug='p'`)
	}
	projRefusal(t, s.SaveSettings(ctx, actor, "p", pick(form("ship it"), "wp-like", map[string]string{"site_url": "https://z.example.test"}), "its settings"), 409, "changed while you were editing")
	cn.Hook = nil

	// a turn-on the project cannot run yet (its workflow has no saved version): refused with the page that fixes it, and the unit rolls everything back (the goals version too)
	x(`UPDATE ao.projects SET active=false WHERE slug='q'`)
	n := hist()
	f := form("run it")
	f.Active, f.MaxAgents = true, 9
	var un dom.Unready
	if err := s.SaveSettings(ctx, actor, "q", f, "its settings"); !errors.As(err, &un) || !slices.ContainsFunc(un.Fixes, func(g dom.Gap) bool { return g.Href == "/projects/q/workflow" }) {
		t.Fatalf("turn-on: %v %+v", err, un.Fixes)
	}
	q, _, _ := s.Page(ctx, "q")
	if q.Active || q.MaxAgents == 9 || q.Goals != "" || hist() != n || count(`SELECT count(*) FROM ao.goals_versions WHERE project_id=$1`, q.ID) != 0 {
		t.Fatalf("a refused turn-on left rows: %+v", q)
	}
	// a read outside a unit cannot write
	if err := pb.Unit().Read().Projects().Save(ctx, p, by); !errors.Is(err, integrations.ErrReadOnly) {
		t.Fatalf("read-only: %v", err)
	}
}

func projRefusal(t *testing.T, err error, code int, words string) {
	t.Helper()
	var rf contract.Refusal
	if !errors.As(err, &rf) || rf.Code != code || !strings.Contains(rf.Text, words) {
		t.Fatalf("want a %d refusal with %q, got %v", code, words, err)
	}
}
