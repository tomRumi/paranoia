package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

const leaked = "ZZ-oat-LEAKEDvalue0123456789"

func withStdin(t *testing.T, text string) {
	t.Helper()
	r, w, _ := os.Pipe()
	w.WriteString(text)
	w.Close()
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old })
}

// The scrub takes a value out of stored files in place, keeps the rest, never deletes, never follows a link, and says counts only.
func TestScrubRemovesTheValuesInPlaceAndCountsThem(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "outbox", "export"), 0o755)
	tr := filepath.Join(d, "outbox", "export", "transcript.md")
	os.WriteFile(tr, []byte("## assistant\nCLAUDE_CODE_OAUTH_TOKEN="+leaked+"\nnext line\n"), 0o644)
	os.WriteFile(filepath.Join(d, "outbox", "clean.txt"), []byte("nothing here"), 0o644)
	outside := filepath.Join(t.TempDir(), "outside")
	os.WriteFile(outside, []byte(leaked), 0o600)
	os.Symlink(outside, filepath.Join(d, "outbox", "link"))
	withStdin(t, leaked+"\nshort\n")
	if rc := scrubCmd(context.Background(), []string{d}); rc != 0 {
		t.Fatalf("rc %d", rc)
	}
	b, _ := os.ReadFile(tr)
	if string(b) != "## assistant\nCLAUDE_CODE_OAUTH_TOKEN=[redacted]\nnext line\n" {
		t.Fatalf("transcript: %q", b)
	}
	if b, _ := os.ReadFile(outside); string(b) != leaked {
		t.Error("a file behind a link was changed")
	}
	if _, err := os.Stat(filepath.Join(d, "outbox", "clean.txt")); err != nil {
		t.Error("a clean file is gone")
	}
}

func TestScrubWithNoValueDoesNothingAndSaysSo(t *testing.T) {
	withStdin(t, "\nshort\n")
	if rc := scrubCmd(context.Background(), []string{t.TempDir()}); rc != 2 {
		t.Fatalf("rc %d", rc)
	}
}

// --db cleans log lines, of one project when asked; another project's lines are not touched.
func TestScrubCleansLogLinesOfTheNamedProjectOnly(t *testing.T) {
	ctx := context.Background()
	dsn := dbtest.New(t)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	r1, _, err := dbtest.InsertRun(ctx, pool, "scrub-1", "rw", "", 901) // project demo
	if err != nil {
		t.Fatal(err)
	}
	r2, _, _ := dbtest.InsertRun(ctx, pool, "scrub-2", "rw", "", 902)
	pool.Exec(ctx, `UPDATE ao.runs SET project_id=(SELECT id FROM ao.projects WHERE slug<>'demo' ORDER BY id LIMIT 1) WHERE id=$1`, r2)
	for _, r := range []int64{r1, r2} {
		pool.Exec(ctx, `INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,1,'tool','TOKEN=`+leaked+` end')`, r)
		if _, err := pool.Exec(ctx, `INSERT INTO ao.run_checks(run_id,card_id,command,state,exit_code,output,closed_at) SELECT id, card_id, 'echo `+leaked+`', 'done', 0, '`+leaked+` end', now() FROM ao.runs WHERE id=$1`, r); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AO_DSN", dsn)
	withStdin(t, leaked+"\n")
	if rc := scrubCmd(ctx, []string{"--db", "--project", "demo"}); rc != 0 {
		t.Fatalf("rc %d", rc)
	}
	text := func(r int64) string {
		var s string
		pool.QueryRow(ctx, `SELECT text FROM ao.log_lines WHERE run_id=$1`, r).Scan(&s)
		return s
	}
	if text(r1) != "TOKEN=[redacted] end" || !strings.Contains(text(r2), "LEAKEDvalue") {
		t.Fatalf("project demo: %q, the other project: %q", text(r1), text(r2))
	}
	check := func(r int64) string {
		var s string
		pool.QueryRow(ctx, `SELECT command||' | '||output FROM ao.run_checks WHERE run_id=$1`, r).Scan(&s)
		return s
	}
	if check(r1) != "echo [redacted] | [redacted] end" || !strings.Contains(check(r2), "LEAKEDvalue") {
		t.Fatalf("check records: project demo %q, the other project %q", check(r1), check(r2))
	}
}
