package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	wf "agent_orchestrator/pkg/domain/workflows"
	svc "agent_orchestrator/pkg/service/workflows"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/pkg/wfbind"
)

// The workflows service on Postgres: the same version rows, history rows and refusals the memfake gives (pkg/service/workflows tests), and the unit's rollback.
func TestWorkflowsServiceOnPostgres(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var by int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id`).Scan(&by)
	b := wfbind.Binder{DB: pool}
	s := &svc.Service{UoW: b.Unit(), Ask: b}
	if _, err := s.New(ctx, 0, "tpl", "", ""); err == nil {
		t.Fatal("no actor accepted")
	}
	if _, err := s.New(ctx, 1, "project-x", "", ""); err == nil {
		t.Fatal("project- prefix accepted")
	}
	if slug, err := s.New(ctx, contract.ActorID(by), "tpl", "Tpl", ""); err != nil || slug != "tpl" {
		t.Fatalf("%q %v", slug, err)
	}
	if _, err := s.New(ctx, contract.ActorID(by), "tpl", "", ""); err == nil || !strings.Contains(err.Error(), "taken") {
		t.Fatalf("a taken name: %v", err)
	}
	if _, err := s.New(ctx, contract.ActorID(by), "dup", "", "ghost"); !errors.Is(err, wf.ErrNoWorkflow) {
		t.Fatalf("%v", err)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.workflows WHERE slug IN ('dup')`).Scan(&n)
	if n != 0 {
		t.Fatal("a refused New left a workflow behind")
	}
	x, err := s.Workflow(ctx, "tpl")
	if err != nil || x.Version != 1 || x.G == nil || x.Kind != "template" {
		t.Fatalf("%+v %v", x, err)
	}
	g := x.G
	g.Nodes[0].Cfg.Name = "Renamed"
	if _, err := s.Save(ctx, contract.ActorID(by), "tpl", x.VersionID+1, "", g); err == nil || !strings.Contains(err.Error(), "saved meanwhile") {
		t.Fatalf("stale: %v", err)
	}
	ver, err := s.Save(ctx, contract.ActorID(by), "tpl", x.VersionID, "renamed", g)
	if err != nil || ver != 2 {
		t.Fatalf("%d %v", ver, err)
	}
	if _, err := s.Save(ctx, contract.ActorID(by), "tpl", x.VersionID, "", g); err == nil {
		t.Fatal("a second save on the old base")
	}
	var act, link, note string
	if err := pool.QueryRow(ctx, `SELECT h.action, h.link, v.note FROM ao.history h, ao.workflow_versions v WHERE h.action='workflow.saved' AND v.version=2`).Scan(&act, &link, &note); err != nil || link != "/workflows/tpl/versions" || note != "renamed" {
		t.Fatalf("%v %q %q", err, link, note)
	}
	cur, _ := s.Workflow(ctx, "tpl")
	if r, err := s.Restore(ctx, contract.ActorID(by), "tpl", cur.VersionID, 1); err != nil || r != 3 {
		t.Fatalf("%d %v", r, err)
	}
	if _, err := s.Restore(ctx, contract.ActorID(by), "tpl", cur.VersionID, 1); err == nil {
		t.Fatal("restore on a stale base")
	}
	vs, _ := s.Versions(ctx, &cur)
	if len(vs) != 3 || vs[0].Version != 3 || !vs[0].Current || vs[1].Current {
		t.Fatalf("%+v", vs)
	}
	// a project's own workflow: Update from template, the template's current version recorded
	tplID := cur.ID
	dbtest.Project(t, ctx, pool, "tpl", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, tplID)
	ws, err := s.ProjectWorkflow(ctx, "p")
	if err != nil || ws != "project-p" {
		t.Fatalf("%q %v", ws, err)
	}
	cur, _ = s.Workflow(ctx, "tpl")
	pw, _ := s.Workflow(ctx, ws)
	if _, _, err := s.UpdateFromTemplate(ctx, contract.ActorID(by), "p", "tpl", pw.VersionID, cur.VersionID); err == nil || !strings.Contains(err.Error(), "Nothing changed") {
		t.Fatalf("%v", err)
	}
	up, err := s.UpdateView(ctx, "p", "")
	if err != nil || up.Pick != "tpl" || up.T == nil || up.Copied == nil {
		t.Fatalf("%+v %v", up, err)
	}
	ts, _ := s.Templates(ctx)
	if len(ts) != 1 || strings.Join(ts[0].Used, ",") != "p" || ts[0].Version != 3 {
		t.Fatalf("%+v", ts)
	}
	used, nv := s.Header(ctx, &cur)
	if len(used) != 0 || nv != 3 {
		t.Fatalf("%v %d", used, nv)
	}
	m := s.MetaFor(ctx, g)
	if len(m.Roles) == 0 || len(m.Servers) == 0 {
		t.Fatalf("%+v", m)
	}
	// reads never write
	if _, _, err := b.Unit().Read().Workflows().Create(ctx, "zz", "zz"); !errors.Is(err, integrations.ErrReadOnly) {
		t.Fatalf("%v", err)
	}
	// a unit that fails after a write leaves nothing: the new row and its history roll back together
	err = b.Unit().Do(ctx, func(c context.Context, r wf.Repos) error {
		if _, _, err := r.Workflows().Create(c, "gone", "gone"); err != nil {
			return err
		}
		return errors.New("stop")
	})
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.workflows WHERE slug='gone'`).Scan(&n)
	if err == nil || n != 0 {
		t.Fatalf("%v %d", err, n)
	}
}
