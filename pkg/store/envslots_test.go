package store_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

func jsonEqual(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		t.Fatalf("not JSON: %s or %s", a, b)
	}
	return reflect.DeepEqual(x, y)
}

// A slot answer is part of the env version (design v3 M4 §5): a run started before an edit keeps the answers of the version it was started with, a run started after it (and
// the run that would start now) reads the edit, and the edit is a new version whose mirror (projects.mcp_slots, for the binary before 0731) holds it, "none" as 0.
func TestARunKeepsTheSlotAnswersOfItsEnvVersion(t *testing.T) {
	ctx, pool, run := planRig(t)
	var site, env, sys int64
	pool.QueryRow(ctx, `SELECT (SELECT id FROM ao.mcp_servers WHERE name='slot_site'), (SELECT id FROM ao.envs WHERE name='demo'), (SELECT id FROM ao.actors WHERE name='system')`).Scan(&site, &env, &sys)
	if _, err := store.NewEnvVersion(ctx, pool, env, sys, store.EnvChange{Slots: map[string]environment.SlotAnswer{"target": {None: true}, "browser": {Server: site}}, Note: "the owner's edit"}); err != nil {
		t.Fatal(err)
	}
	in, err := store.PlanInputs(ctx, pool, store.RunPlanKey(run))
	if err != nil || !reflect.DeepEqual(in.Env.Slots, map[string]environment.SlotAnswer{"target": {Server: site}}) {
		t.Fatalf("the run's answers moved with the edit: %v %+v", err, in.Env.Slots)
	}
	if p := environment.Compose(in); len(p.Targets) != 0 || hasTool(p, site) {
		t.Fatalf("the slot's old answer grants a target (the project's targets are the only source): %+v", p)
	}
	edited := wouldRun(t, ctx, pool, "R-slots-after", 9004)
	after, err := store.PlanInputs(ctx, pool, store.RunPlanKey(edited))
	want := map[string]environment.SlotAnswer{"target": {None: true}, "browser": {Server: site}}
	if err != nil || !reflect.DeepEqual(after.Env.Slots, want) {
		t.Fatalf("a run started after the edit does not read it: %v %+v", err, after.Env.Slots)
	}
	if p := environment.Compose(after); len(p.Targets) != 0 || hasTool(p, site) {
		t.Fatalf("a target answered None gives nothing: targets %+v %+v", p.Targets, p.Tools)
	}
	if would, err := store.PlanInputs(ctx, pool, store.WouldBePlanKey("demo", "n3")); err != nil || !reflect.DeepEqual(would.Env.Slots, want) {
		t.Fatalf("the run that would start now does not read the edit: %v %+v", err, would.Env.Slots)
	}
	var mirror string
	pool.QueryRow(ctx, `SELECT mcp_slots::text FROM ao.projects WHERE slug='demo'`).Scan(&mirror)
	if !jsonEqual(t, mirror, `{"target": 0, "browser": `+strconv.FormatInt(site, 10)+`}`) {
		t.Fatalf("the mirror of the edit: %s", mirror)
	}
}

func hasTool(p environment.RunPlan, id int64) bool {
	for _, u := range p.Tools {
		if u.ID == id {
			return true
		}
	}
	return false
}

// The rollback (design v3 M4 §8): the binary before 0731 reads projects.mcp_slots with its own code, copied here as it was at d1ecd4c (pkg/wfbind/wfbind.go:109 filled,
// pkg/store/plan.go:132 the grant's slots, pkg/broker/ready.go:83 the target check). On a migrated database where the owner then answered a slot None, that code binds the same
// slots and grants the same servers as this binary reads from the env version, and its target check finds the same server.
func TestThePreviousBinaryBindsAndGrantsTheSameOnTheMirror(t *testing.T) {
	ctx, pool, run := planRig(t)
	var site, env, sys int64
	pool.QueryRow(ctx, `SELECT (SELECT id FROM ao.mcp_servers WHERE name='slot_site'), (SELECT id FROM ao.envs WHERE name='demo'), (SELECT id FROM ao.actors WHERE name='system')`).Scan(&site, &env, &sys)
	if _, err := store.NewEnvVersion(ctx, pool, env, sys, store.EnvChange{Slots: map[string]environment.SlotAnswer{"playwright": {None: true}}, Note: "no browser"}); err != nil {
		t.Fatal(err)
	}
	run = wouldRun(t, ctx, pool, "R-slots-none", 9005)
	var mirror, slots []byte
	pool.QueryRow(ctx, `SELECT p.mcp_slots, ev.slots FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE p.slug='demo'`).Scan(&mirror, &slots)

	if got, want := oldFilled(mirror), environment.Answered(slots); !reflect.DeepEqual(got, want) || !got["playwright"] || !got["target"] {
		t.Fatalf("binding: the old binary counts %v filled, this one %v", got, want)
	}
	in, err := store.PlanInputs(ctx, pool, store.RunPlanKey(run))
	if err != nil {
		t.Fatal(err)
	}
	old := in
	old.Env.Slots = oldSlotServers(mirror)
	if a, b := environment.Compose(old), environment.Compose(in); !reflect.DeepEqual(a.Tools, b.Tools) {
		t.Fatalf("grants: the old binary gives %+v, this one %+v", a.Tools, b.Tools)
	}
	var oldTarget bool
	pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ao.projects p, ao.mcp_servers m WHERE p.slug='demo' AND m.name='slot_site' AND p.mcp_slots->>'target' = m.id::text)`).Scan(&oldTarget)
	if !oldTarget {
		t.Fatalf("the target check: old %v", oldTarget)
	}
	var none bool
	pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ao.projects p, ao.mcp_servers m WHERE p.slug='demo' AND p.mcp_slots->>'playwright' = m.id::text)`).Scan(&none)
	if none {
		t.Fatal("the old target check matches a server for a slot answered None")
	}
}

// oldFilled is wfbind.filled at d1ecd4c.
func oldFilled(raw []byte) map[string]bool {
	var m map[string]any
	json.Unmarshal(raw, &m)
	out := map[string]bool{}
	for k, v := range m {
		if v != nil {
			out[k] = true
		}
	}
	return out
}

// oldSlotServers is the slot read of store.loadPlanEnv at d1ecd4c.
func oldSlotServers(raw []byte) map[string]environment.SlotAnswer {
	var fill map[string]json.Number
	if json.Unmarshal(raw, &fill) != nil {
		return nil
	}
	out := map[string]environment.SlotAnswer{}
	for slot, v := range fill {
		if id, err := v.Int64(); err == nil && id > 0 {
			out[slot] = environment.SlotAnswer{Server: id}
		}
	}
	return out
}

// planRig is a seeded database with the server slot_site, demo's target answered with it, and a run of n3 of the software template (whose n3 lists target and playwright)
// started on demo's current env version.
func planRig(t *testing.T) (context.Context, *pgxpool.Pool, int64) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy) VALUES ('slot_site','http','http://127.0.0.1:8326/mcp','gateway_allowlist')`); err != nil {
		t.Fatal(err)
	}
	dbtest.Slots(t, ctx, pool, "demo", `jsonb_build_object('target',(SELECT id FROM ao.mcp_servers WHERE name='slot_site'))`)
	return ctx, pool, wouldRun(t, ctx, pool, "R-slots", 9003)
}

// wouldRun is a run of n3 of the software template, started now on demo's current env version, as the engine pins one.
func wouldRun(t *testing.T, ctx context.Context, pool *pgxpool.Pool, key string, no int) int64 {
	t.Helper()
	run, _, err := dbtest.InsertRun(ctx, pool, key, "ro", "", no)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.runs r SET env_version_id=e.current_version_id, node_id='n3',
		workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1)
		FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id WHERE p.slug='demo' AND r.id=$1`, run); err != nil {
		t.Fatal(err)
	}
	return run
}
