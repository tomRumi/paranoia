package deputy_test

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/store/dbtest"
)

// Both of the checks' alerts, a card's and a project's, name the project, so its archive or delete closes them.
func TestTheChecksAlertsNameTheirProject(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	f.checks.Alerts = ops.Store{DB: f.pool}
	chatID, _, err := f.checks.R.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:1:m1", Agent: deputy.Agent, Mode: "rw"})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := f.tools.Call(ctx, chatID, "record_check", `{"card":"`+f.key()+`","verdict":"fail","summary":"The diff misses the footer."}`); err != nil {
		t.Fatal(out, err)
	}
	dbtest.UnownEnvs(t, ctx, f.pool, "p.slug='demo'")
	if _, err := f.checks.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	f.checks.Wait()
	var got string
	if err := f.pool.QueryRow(ctx, `SELECT coalesce(string_agg(a.key||'='||coalesce(p.slug,'box'), ' ' ORDER BY a.key COLLATE "C"), '') FROM ao.alerts a LEFT JOIN ao.projects p ON p.id=a.project_id WHERE a.resolved_at IS NULL`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "deputy-check-slot:demo=demo deputy-check:" + f.key() + "=demo"; got != want {
		t.Errorf("open alerts %q; want %q", got, want)
	}
}
