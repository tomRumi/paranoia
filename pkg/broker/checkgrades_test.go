package broker

import (
	"fmt"
	"os"
	"testing"
)

// Beside another check of its Checks step a run's pass does not replace a fail (PAR-293); the other check's later run replaces its own fail.
func TestAPassDoesNotReplaceAnotherChecksFail(t *testing.T) {
	raw, err := os.ReadFile("../../ci/engine/gate/checks_step.json")
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, opts{mode: "ro"})
	setCriteria(w, "the README says hello")
	submit := gateStep(t, w, "reviewer", "k1")
	productRecordsTheChange(w, aChange)
	must := func(sql string, a ...any) {
		t.Helper()
		if _, err := w.pool.Exec(ctxB, sql, a...); err != nil {
			t.Fatal(err)
		}
	}
	must(`WITH v AS (INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,created_by)
		SELECT workflow_id, version+1, $2, 'checks', created_by FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1 RETURNING id)
		UPDATE ao.runs SET workflow_version_id=(SELECT id FROM v) WHERE id=$1`, w.runID, raw)
	other := func(n int, grade string) int64 { // a run of the other check, ended, with its grade on the row as the broker writes it
		var id int64
		if err := w.pool.QueryRow(ctxB, `INSERT INTO ao.runs OVERRIDING SYSTEM VALUE SELECT (jsonb_populate_record(r, jsonb_build_object('id', r.id+$2::int, 'run_key', r.run_key||$2, 'container_name', 'other'||$2,
			'node_id', 'k2', 'status', 'ok', 'result', jsonb_build_object('criteria', jsonb_build_array(jsonb_build_object('id','A1','grade',$3::text,'evidence','seen by the other')))))).*
			FROM ao.runs r WHERE id=$1 RETURNING id`, w.runID, n+100, grade).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	row := func() string {
		return w.q(`(SELECT passed::text||' '||set_by FROM ao.card_criteria WHERE card=(SELECT card_id FROM ao.runs WHERE id=` + fmt.Sprint(w.runID) + `) AND id='A1')`)
	}
	pass := func() {
		t.Helper()
		if out, isErr := submit(map[string]any{"verdict": "approve", "summary": "fine", "ruled_out": []string{"x"}, "criteria": okA1}); isErr {
			t.Fatal(out)
		}
	}
	failed := other(1, "fail")
	pass()
	if got, want := row(), fmt.Sprintf("false R-%d", failed); got != want {
		t.Errorf("after a pass beside a fail the row is %q, want %q", got, want)
	}
	other(2, "pass") // its later run
	pass()
	if got, want := row(), fmt.Sprintf("true R-%d", w.runID); got != want {
		t.Errorf("after both pass the row is %q, want %q", got, want)
	}
}
