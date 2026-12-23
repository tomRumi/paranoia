package main

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// card_slow reads cardStays: an archived project's cards are not in it, so a card stuck there cannot hold that alert open for ever.
func TestCardStaysLeaveOutArchivedProjects(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	_, card, err := dbtest.InsertRun(ctx, pool, "stay-1", "rw", "", 901) // project demo
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE ao.cards c SET workflow_version_id=w.current_version_id FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id WHERE p.id=c.project_id AND c.id=$1`,
		`INSERT INTO ao.history(actor_id, kind, action, card_id, summary, after) SELECT a.id,'card',e.action,$1,'x',jsonb_build_object('stage',e.stage)
			FROM ao.actors a, (VALUES ('card.placed','build'),('card.moved','done')) e(action,stage) WHERE a.name='system'`,
	} {
		if _, err := pool.Exec(ctx, q, card); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if l, err := cardStays(ctx, pool); err != nil || len(l) == 0 {
		t.Fatalf("an active project's card: %d stays, err %v", len(l), err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.projects SET archived_at=now() WHERE slug='demo'`); err != nil {
		t.Fatal(err)
	}
	if l, err := cardStays(ctx, pool); err != nil || len(l) != 0 {
		t.Errorf("an archived project's card: %d stays, err %v", len(l), err)
	}
}
