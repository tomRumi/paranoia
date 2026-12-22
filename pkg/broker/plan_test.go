package broker

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/store"
)

// Design v3 M4 §3.3: the plan the grant records on the run when it opens is the plan the page shows for the run's step (the Environment repository's would-be read, composed
// by the one rule), and it stays what the run was given: a version saved afterwards changes the page and not the run's record. A write that cannot happen fails the start in words.
func TestTheGrantRecordsThePlanThePageShows(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	ctx := context.Background()
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := w.pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// the run of n3 (the engineer's read-only step) on demo's current versions and the engineer's current harness, as the engine pins them now
	x(`UPDATE ao.runs r SET workflow_version_id=w.current_version_id, env_version_id=e.current_version_id,
		harness_version_id=(SELECT hv.id FROM ao.harness_versions hv JOIN ao.agent_versions av ON av.harness_name=hv.name WHERE av.id=r.agent_version_id AND hv.is_current)
		FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id JOIN ao.workflows w ON w.id=p.workflow_id WHERE p.slug='demo' AND r.id=$1`, w.runID)
	x(`INSERT INTO ao.secret_refs(name, bao_path, bao_field, label) VALUES ('plan-file','agent_orchestrator/ci/up','value','Site admin')`)
	x(`UPDATE ao.env_versions SET skills='{greet}', secrets=jsonb_build_array(jsonb_build_object('secret_ref_id',(SELECT id FROM ao.secret_refs WHERE name='plan-file'),'file_name','admin-password','in_ro',true))
		WHERE id=(SELECT env_version_id FROM ao.runs WHERE id=$1)`, w.runID)

	g, err := BuildGrant(ctx, w.pool, w.key)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := RecordGrant(ctx, w.pool, g, w.dir); err != nil || !changed {
		t.Fatalf("the grant and its plan are not recorded: %v %v", changed, err)
	}
	recorded, _, ok, err := store.RecordedPlan(ctx, w.pool, w.runID)
	if err != nil || !ok {
		t.Fatalf("no plan on the run: %v %v", ok, err)
	}
	page := func() environment.RunPlan {
		t.Helper()
		in, err := store.UnitOfWork{DB: w.pool}.Read().Environments().PlanInputs(ctx, "demo", "n3")
		if err != nil {
			t.Fatal(err)
		}
		return environment.Compose(in)
	}
	if want := page(); !reflect.DeepEqual(recorded, want) {
		t.Fatalf("the run's recorded plan is not the page's plan of its step:\n run %+v\npage %+v", recorded, want)
	}
	if len(recorded.Tools) == 0 || recorded.Tools[0].Name != "site" || len(recorded.Files) != 1 || recorded.Files[0].Credential != "Site admin" || recorded.Harness == "" ||
		!reflect.DeepEqual(recorded.Skills[len(recorded.Skills)-1], environment.SkillUse{Name: "greet", Why: environment.WhyProject}) {
		t.Fatalf("the plan does not hold the run's tools, credential name, harness and skills: %+v", recorded)
	}
	if again, err := RecordGrant(ctx, w.pool, g, w.dir); err != nil || again {
		t.Fatalf("opening the same grant again: changed=%v %v", again, err)
	}

	// a version saved after the start: the page shows it, the run keeps its record
	x(`WITH v AS (INSERT INTO ao.env_versions(env_id,version,image_ref,created_by,mcp_server_ids) SELECT env_id, version+1, image_ref, created_by, '{}' FROM ao.env_versions WHERE id=(SELECT env_version_id FROM ao.runs WHERE id=$1) RETURNING id, env_id)
		UPDATE ao.envs SET current_version_id=(SELECT id FROM v) WHERE id=(SELECT env_id FROM v)`, w.runID)
	after, _, _, _ := store.RecordedPlan(ctx, w.pool, w.runID)
	if p := page(); reflect.DeepEqual(p, recorded) || !reflect.DeepEqual(after, recorded) {
		t.Fatalf("after an edit the page must move and the run's record must not:\npage %+v\nrun  %+v", p, after)
	}

	// a run that is no longer starting or running gets no plan written: its start fails in words
	x(`UPDATE ao.runs SET status='ok', plan=NULL WHERE id=$1`, w.runID)
	if _, err := RecordGrant(ctx, w.pool, g, w.dir); err == nil || !strings.Contains(err.Error(), "does not start") {
		t.Fatalf("a grant with no plan written must fail the start in words: %v", err)
	}
}
