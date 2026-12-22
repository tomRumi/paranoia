package store_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/graph"
	svcint "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/wfbind"
)

// The plan's reader gives a run its project's live targets, each with its server's address; one removed is not there. The tool server's uses name the target, not the slot a project that
// has targets answers with the same server.
func TestPlanInputsReadsTheProjectsLiveTargets(t *testing.T) {
	ctx, pool, run := planRig(t)
	uow := store.UnitOfWork{DB: pool}
	var by int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&by)
	var sid int64
	pool.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name='slot_site'`).Scan(&sid)
	var tg integrations.Target
	if err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) (err error) {
		tg, err = r.Targets().Add(ctx, "demo", "preview", false, sid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	in, err := store.PlanInputs(ctx, pool, store.RunPlanKey(run))
	if err != nil || len(in.Targets) != 1 || in.Targets[0].Name != "preview" || in.Targets[0].Server != sid || in.Targets[0].MayChange || in.Targets[0].Address == "" {
		t.Fatalf("targets: %+v %v", in.Targets, err)
	}
	if p := environment.Compose(in); len(p.Targets) != 1 || p.Targets[0].Access != "ro" {
		t.Fatalf("plan: %+v", p.Targets)
	}
	ts, _ := uow.Read().ToolServers().Get(ctx, "slot_site")
	var kinds []integrations.UseKind
	for _, u := range ts.UsedBy {
		if u.Project == "demo" {
			kinds = append(kinds, u.Kind)
		}
	}
	for _, k := range kinds {
		if k == integrations.UseSlot {
			t.Fatalf("the slot target is counted as a holder while the project has targets: %+v", ts.UsedBy)
		}
	}
	if err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error { return r.Targets().Drop(ctx, tg.ID) }); err != nil {
		t.Fatal(err)
	}
	if in, _ := store.PlanInputs(ctx, pool, store.RunPlanKey(run)); len(in.Targets) != 0 {
		t.Fatalf("a removed target is still read: %+v", in.Targets)
	}
	_ = by
}

// Binding reads the targets: a project that has one has the slot target answered, and each target comes with its access (wfbind.Get, the designer's and the engine's reader).
func TestBindingReadsTheProjectsTargets(t *testing.T) {
	ctx, pool, _ := planRig(t)
	uow := store.UnitOfWork{DB: pool}
	if _, err := pool.Exec(ctx, `UPDATE ao.env_versions SET slots='{}'::jsonb WHERE id=(SELECT e.current_version_id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.slug='demo')`); err != nil {
		t.Fatal(err)
	}
	p, err := wfbind.Get(ctx, pool, "demo")
	if err != nil || p.P.ServerSlots["target"] || len(p.P.Targets) != 0 {
		t.Fatalf("no target: %+v %v", p.P, err)
	}
	var sid int64
	pool.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name='slot_site'`).Scan(&sid)
	var other int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy) VALUES ('second_site','http','http://127.0.0.1:8327/mcp','gateway_allowlist') RETURNING id`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		if _, err := r.Targets().Add(ctx, "demo", "preview", true, sid); err != nil {
			return err
		}
		_, err := r.Targets().Add(ctx, "demo", "live", false, other)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p, err = wfbind.Get(ctx, pool, "demo")
	want := []graph.BindTarget{{Name: "live"}, {Name: "preview", MayChange: true}}
	if err != nil || !p.P.ServerSlots["target"] || !reflect.DeepEqual(p.P.Targets, want) {
		t.Fatalf("two targets: %+v %v", p.P, err)
	}
}

// A run that is going holds every server its recorded plan grants, a target's included: the server's uses name the run, and its Remove is refused naming it (PR 102's rule); once the run
// has ended the server goes.
func TestALiveRunHoldsTheServersItsPlanGrants(t *testing.T) {
	ctx, pool, run := planRig(t)
	uow := store.UnitOfWork{DB: pool}
	var sid int64
	pool.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name='slot_site'`).Scan(&sid)
	if err := uow.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		_, err := r.Targets().Add(ctx, "demo", "preview", false, sid)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET status='running', plan=jsonb_build_object('tools', jsonb_build_array(jsonb_build_object('id',$2::bigint,'name','slot_site')), 'targets', jsonb_build_array(jsonb_build_object('id',$2::bigint,'name','preview','access','ro'))) WHERE id=$1`, run, sid); err != nil {
		t.Fatal(err)
	}
	ts, err := uow.Read().ToolServers().Get(ctx, "slot_site")
	var live []string
	for _, u := range ts.UsedBy {
		if u.Kind == integrations.UseLiveRun {
			live = append(live, u.Name)
		}
	}
	if err != nil || len(live) != 1 {
		t.Fatalf("the live run holds the server it was granted: %+v %v", ts.UsedBy, err)
	}
	svc := &svcint.ToolServers{UoW: uow}
	err = svc.Remove(ctx, 1, "slot_site")
	var cr *integrations.CannotRemove
	if !errors.As(err, &cr) || len(cr.Live) != 1 || cr.Live[0].Name != live[0] || !strings.Contains(err.Error(), live[0]) {
		t.Fatalf("Remove while the run is going: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET status='ok' WHERE id=$1`, run); err != nil {
		t.Fatal(err)
	}
	var by int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&by)
	if err := svc.Remove(ctx, by, "slot_site"); err != nil {
		t.Fatalf("Remove after the run ended: %v", err)
	}
}
