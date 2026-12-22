package agentfs

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// fn-evid left one gap: a screenshot stored BEFORE the importer judged the bytes (an .html with the kind screenshot, an artifact of type text/html) still counted at the gate, which only asked that an
// artifact exists. The gate reads the stored type through evidence.Typed, the one rule the importer applies: only an artifact of an image type counts as a screenshot, however it got there.
func TestAScreenshotStoredAsAWebPageDoesNotCountAtTheGate(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hd := t.TempDir()
	os.WriteFile(filepath.Join(hd, "run"), []byte("#!/bin/sh\n"), 0o755)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: hd, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	runID, cardID, err := dbtest.InsertRun(ctx, pool, "old-shot", "rw", "", 703)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=$1)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$1)||':x' WHERE id=$2`, cardID, runID); err != nil {
		t.Fatal(err)
	}
	var actor int64
	pool.QueryRow(ctx, `SELECT agent_id FROM ao.runs WHERE id=$1`, runID).Scan(&actor)
	store1 := func(sum, name, mime string) {
		t.Helper()
		var aid int64
		if err := pool.QueryRow(ctx, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES ($1,$2,$3,64) RETURNING id`, sum, name, mime).Scan(&aid); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO ao.evidence(card_id,run_id,kind,title,artifact_id,created_by) VALUES ($1,$2,'screenshot',$3,$4,$5)`, cardID, runID, name, aid, actor); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.projects SET evidence=jsonb_build_object('kind','web','url','https://site.example') WHERE id=(SELECT project_id FROM ao.cards WHERE id=$1)`, cardID); err != nil { // a screenshot is asked only of a web project (evidence.Asked)
		t.Fatal(err)
	}
	gate := &graph.Node{ID: "n1", Type: "gate"}
	gate.Cfg.Evidence = graph.EvidenceList{{Kind: "screenshot", Label: "Screenshot", Required: true}}
	missing := func() []string {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		m, err := evidence.Checker{}.Check(ctx, tx, cardID, gate, 0)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	store1("0a", "old.html", "text/html")
	store1("0b", "old.txt", "text/plain")
	if m := missing(); len(m) != 1 {
		t.Fatalf("the gate passed on screenshots stored as a web page and as text (missing = %v)", m)
	}
	store1("0c", "gif.gif", "image/gif")
	if m := missing(); len(m) != 1 {
		t.Fatalf("a GIF is not one of the types of a screenshot (evidence.Typed): the gate passed (missing = %v)", m)
	}
	store1("0d", "real.png", "image/png")
	if m := missing(); len(m) != 0 {
		t.Fatalf("the gate did not pass on a stored PNG (missing = %v)", m)
	}
}
