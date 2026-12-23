package store_test

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The model the harness says answered joins what the run already holds in resolved_models; a value of the wrong type, or a report with none, leaves it.
func TestAReportKeepsTheModelThatAnswered(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "R-answered", "ro", "", 9004)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET resolved_models='{"subagent":"s"}' WHERE id=$1`, run); err != nil {
		t.Fatal(err)
	}
	for _, report := range []string{`{"answered_model":"claude-opus-5-6"}`, `{"answered_model":7}`, `{}`} {
		if err := store.RecordReport(ctx, pool, run, []byte(report)); err != nil {
			t.Fatal(err)
		}
		var answered, sub string
		if err := pool.QueryRow(ctx, `SELECT coalesce(resolved_models->>'answered',''), coalesce(resolved_models->>'subagent','') FROM ao.runs WHERE id=$1`, run).Scan(&answered, &sub); err != nil {
			t.Fatal(err)
		}
		if answered != "claude-opus-5-6" || sub != "s" {
			t.Fatalf("after %s: answered %q, subagent %q", report, answered, sub)
		}
	}
}
