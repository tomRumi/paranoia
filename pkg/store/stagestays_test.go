package store_test

import (
	"context"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// R46 item 3: the stays are read from the stage the engine writes on its history rows (after.stage). A real engine places a card in Build and the owner moves it back to Backlog;
// the history gives two stays, Build (closed when it left) and Backlog (open). This holds the reading to what the engine writes: a row that stops carrying the stage turns it red.
func TestTheStaysOfACardComeFromTheEnginesHistory(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var owner, card int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id`).Scan(&owner)
	pool.QueryRow(ctx, `SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.slug='demo' ORDER BY c.no LIMIT 1`).Scan(&card)
	eng, err := engine.New(pool, engine.Deps{}, engine.Config{})
	if err != nil {
		t.Fatal(err)
	}
	tx, _ := pool.Begin(ctx)
	if err := eng.Place(ctx, tx, card, "build", contract.ActorID(owner)); err != nil {
		t.Fatal(err)
	}
	tx.Commit(ctx)
	if _, err := engine.Apply(ctx, eng, pool, contract.Command{ID: "stays-back", Kind: "move", Card: card, By: contract.ActorID(owner), Role: "owner", Decider: true, ToStage: "backlog", Round: -1}); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	pool.QueryRow(ctx, `SELECT w.graph FROM ao.cards c JOIN ao.workflow_versions w ON w.id=c.workflow_version_id WHERE c.id=$1`, card).Scan(&raw)
	g, err := graph.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	all, err := store.CardStageStays(ctx, pool, []int64{card}, func(int64) *graph.Graph { return g })
	if err != nil {
		t.Fatal(err)
	}
	st := all[card]
	if len(st) != 2 || st[0].Stage != "build" || st[0].Name != "Build" || st[0].To.IsZero() || st[1].Stage != "backlog" || !st[1].To.IsZero() {
		t.Fatalf("Build then Backlog, Build closed, Backlog open: %+v", st)
	}
}

// The field alone decides: a row with no stage (from before the field) says nothing, the same stage again is one stay, and the graph only names the stages.
func TestStageStaysReadTheStageField(t *testing.T) {
	g, err := graph.Parse([]byte(`{"schema":1,"implicit":{"backlog":{"key":"backlog","name":"Backlog"},"blocked":{"key":"blocked","name":"Blocked"}},
		"nodes":[{"id":"n1","type":"trigger","cfg":{"name":"Card placed","kind":"owner_places"}},{"id":"n2","type":"stage","cfg":{"key":"build","name":"Build","kind":"work"}},
		{"id":"n3","type":"agent","cfg":{"name":"Do the work"}},{"id":"n5","type":"stage","cfg":{"key":"qa","name":"QA","kind":"work"}},{"id":"n6","type":"agent","cfg":{"name":"Check the result"}},
		{"id":"n8","type":"stage","cfg":{"key":"done","name":"Done","kind":"done"}}],
		"edges":[{"from":"n1","to":"n2","kind":"next"},{"from":"n2","to":"n3","kind":"next"},{"from":"n3","to":"n5","kind":"next"},{"from":"n5","to":"n6","kind":"next"},{"from":"n6","to":"n8","kind":"next"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 14, 8, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	st := store.StageStays(g, []store.StageEvent{
		{Action: "card.placed", Stage: "build", At: at(0)},
		{Action: "card.enter", Stage: "build", At: at(1)},
		{Action: "card.enter", Stage: "qa", At: at(10)},
		{Action: "card.enter", At: at(12)},
		{Action: "card.done", Stage: "done", At: at(30)},
	})
	if len(st) != 3 || st[0].Stage != "build" || st[0].Name != "Build" || !st[0].To.Equal(at(10)) || st[1].Stage != "qa" || !st[1].To.Equal(at(30)) || st[2].Stage != "done" || !st[2].To.IsZero() {
		t.Fatalf("Build 0-10, QA 10-30, Done from 30: %+v", st)
	}
}
