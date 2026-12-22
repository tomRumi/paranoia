package seed

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// A project's mcp.json answers the slots of its environment; a project that has no environment of its own gets no version and no answer, and the count says so (it said
// how many it meant to set). Needs the database.
func TestTheSlotsOfAProjectWithNoEnvironmentAreNotCounted(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	dbtest.NewProject(t, ctx, pool, "bare")
	dbtest.UnownEnvs(t, ctx, pool, "p.slug='bare'")
	if _, err := pool.Exec(ctx, `INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy) VALUES ('site','http','http://127.0.0.1:9/mcp','no_writes')`); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	m := &mcpFile{Slots: map[string]string{"target": "site"}}
	if n, err := m.answerSlots(ctx, tx, "bare"); err != nil || n != 0 {
		t.Fatalf("answerSlots on a project with no environment: %d %v, want 0", n, err)
	}
}
