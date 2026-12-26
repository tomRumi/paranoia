package evidence_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/proof"
	"agent_orchestrator/pkg/runlog"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// PAR-23: a run writes tool lines into its own events.jsonl without running anything, or only attaches a file of its own; the product's collector copies the lines. The refinement
// gate of a files project, the Build gate and a files tester's pass each refuse that, and say which tool makes the record.
func TestAHandWrittenLogAndAnAttachedFileAreNoLook(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, card, err := dbtest.InsertRun(ctx, pool, "k-forged", "ro", "", 906)
	if err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`UPDATE ao.runs SET run_key='card:'||(SELECT uid::text FROM ao.cards WHERE id=$1)||':p'||(SELECT placement_seq FROM ao.cards WHERE id=$1)||':x' WHERE id=$2`, card, run)
	x(`UPDATE ao.projects SET evidence='{"kind":"files"}' WHERE id=(SELECT project_id FROM ao.cards WHERE id=$1)`, card)

	// what the agent's side writes: a command and a read that "ended ok", by hand
	dir := t.TempDir()
	out := filepath.Join(dir, "k-forged", "outbox")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	forged := `{"kind":"tool","text":"Bash {\"command\":\"testdb go test ./...\"}"}` + "\n" + `{"kind":"tool","text":"result ok"}` + "\n" +
		`{"kind":"tool","text":"Read {\"file_path\":\"/work/main.go\"}"}` + "\n" + `{"kind":"tool","text":"result ok"}` + "\n"
	if err := os.WriteFile(filepath.Join(out, "events.jsonl"), []byte(forged), 0o644); err != nil {
		t.Fatal(err)
	}

	gate := func(check string) []string {
		g := &graph.Node{ID: "n7", Type: "gate"}
		g.Cfg.Evidence = graph.EvidenceList{{Kind: "reviewer_check", Label: "Reviewer looked itself", Required: true, Check: json.RawMessage(check)}}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		m, err := evidence.Checker{}.Check(ctx, tx, card, g, run)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	tester := func() []string {
		r, err := proof.Check(ctx, pool, run, proof.Declared{Kind: "files"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r.Missing
	}
	x(`INSERT INTO ao.evidence(card_id,run_id,kind,title,body,created_by) VALUES ($1,$2,'branch_diff','Changed files','diff --git a/f b/f',(SELECT id FROM ao.actors WHERE name='system'))`, card, run)
	refusedAll := func(what string) {
		t.Helper()
		for name, missing := range map[string][]string{
			"the refinement gate of a files project": gate(`{"server_not":"project_memory","class":"read"}`),
			"the Build gate":                         gate(`{"artifact_or_step":true}`),
			"a files tester's pass":                  tester(),
		} {
			t.Logf("%s, asked with %s: missing %q", name, what, missing)
			if len(missing) == 0 {
				t.Errorf("%s passes on %s", name, what)
			} else if all := strings.Join(missing, "; "); !strings.Contains(all, "run_check") {
				t.Errorf("%s refuses %s without naming the tool that makes the look: %s", name, what, all)
			}
		}
	}

	(&runlog.Collector{DB: pool, RunDir: dir}).Once(ctx)
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ao.log_lines WHERE run_id=$1 AND kind='tool'`, run).Scan(&n); err != nil || n != 4 {
		t.Fatalf("the collector copied %d tool lines (%v)", n, err)
	}
	refusedAll("hand-written log lines")

	x(`DELETE FROM ao.log_lines WHERE run_id=$1`, run)
	var aid int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.artifacts(sha256,file_name,mime,size_bytes) VALUES (repeat('a',64),'check.txt','text/plain',4) RETURNING id`).Scan(&aid); err != nil {
		t.Fatal(err)
	}
	x(`INSERT INTO ao.evidence(card_id,run_id,kind,title,artifact_id,created_by) VALUES ($1,$2,'reviewer_check','my checks',$3,(SELECT id FROM ao.actors WHERE name='system'))`, card, run, aid)
	refusedAll("a file of the run's own")

	// emptying, rewriting and deleting events.jsonl change no answer, without a command of Paranoia's and with one
	answers := func() string {
		return fmt.Sprint(gate(`{"server_not":"project_memory","class":"read"}`), gate(`{"artifact_or_step":true}`), tester())
	}
	events := filepath.Join(out, "events.jsonl")
	for _, ran := range []bool{false, true} {
		if ran {
			x(`INSERT INTO ao.run_checks(run_id,card_id,command,state,exit_code,closed_at) VALUES ($1,$2,'go test','done',0,now())`, run, card)
		}
		before := answers()
		for what, change := range map[string]func() error{
			"emptied":   func() error { return os.WriteFile(events, nil, 0o644) },
			"rewritten": func() error { return os.WriteFile(events, []byte(forged+forged), 0o644) },
			"deleted":   func() error { return os.Remove(events) },
		} {
			if err := os.WriteFile(events, []byte(forged), 0o644); err != nil {
				t.Fatal(err)
			}
			(&runlog.Collector{DB: pool, RunDir: dir}).Once(ctx)
			if err := change(); err != nil {
				t.Fatal(err)
			}
			(&runlog.Collector{DB: pool, RunDir: dir}).Once(ctx)
			if got := answers(); got != before {
				t.Errorf("events.jsonl %s (command of Paranoia's: %v): the answer changed from %s to %s", what, ran, before, got)
			}
		}
		if want := "[] [] []"; ran && before != want {
			t.Errorf("with a command that ended with exit code 0: %s, want %s", before, want)
		}
	}
}
