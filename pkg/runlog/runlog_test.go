package runlog_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"agent_orchestrator/pkg/runlog"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// A run's events.jsonl becomes log_lines, once each, in order; a half-written last line waits for its end; a line that is not an event is kept as text; the position survives a second pass.
func TestCollectorCopiesWholeLinesOnce(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "runlog-1", "rw", "placeholder", 91)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "runlog-1", "outbox")
	os.MkdirAll(out, 0o755)
	f := filepath.Join(out, "events.jsonl")
	write := func(s string) {
		fh, _ := os.OpenFile(f, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		fh.WriteString(s)
		fh.Close()
	}
	c := &runlog.Collector{DB: pool, RunDir: dir}
	write(`{"t":1,"kind":"step_start","text":"turn"}` + "\n" + `{"t":2,"kind":"llm","text":"hello"}` + "\n" + "plain words\n" + `{"t":3,"kind":"tool","text":"bash ls"`)
	c.Once(ctx)
	c.Once(ctx) // nothing new: nothing repeated
	rows := func() (kinds, texts []string) {
		r, err := pool.Query(ctx, `SELECT kind, text FROM ao.log_lines WHERE run_id=$1 ORDER BY seq`, run)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		for r.Next() {
			var k, x string
			r.Scan(&k, &x)
			kinds, texts = append(kinds, k), append(texts, x)
		}
		return
	}
	k, x := rows()
	if len(k) != 3 || k[0] != "step_start" || k[1] != "a" || x[1] != "hello" || k[2] != "t" || x[2] != "plain words" {
		t.Fatalf("three whole lines, the half line waits: %v %v", k, x)
	}
	write("}\n")
	c.Once(ctx)
	k, x = rows()
	if len(k) != 4 || k[3] != "tool" || x[3] != "bash ls" {
		t.Fatalf("the finished line arrives once: %v %v", k, x)
	}
	var off int64
	pool.QueryRow(ctx, `SELECT log_offset FROM ao.runs WHERE id=$1`, run).Scan(&off)
	if st, _ := os.Stat(f); off != st.Size() {
		t.Fatalf("offset %d, file %d", off, st.Size())
	}
}

// A chat turn's run is collected like a card's: the collector selects by status only, so the chat thread's live lines (web/screens/chat) have rows to show.
func TestCollectorCopiesAChatRunsLines(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	run, _, err := dbtest.InsertRun(ctx, pool, "runlog-chat", "rw", "placeholder", 92)
	if err != nil {
		t.Fatal(err)
	}
	var chat int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, (SELECT id FROM ao.actors WHERE name='system') FROM ao.agents a WHERE a.name='engineer' RETURNING id`).Scan(&chat); err != nil {
		t.Fatalf("chat row: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET kind='chat', chat_id=$2, card_id=NULL, node_id=NULL, stage_key=NULL WHERE id=$1`, run, chat); err != nil {
		t.Fatalf("chat run: %v", err)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "runlog-chat", "outbox")
	os.MkdirAll(out, 0o755)
	os.WriteFile(filepath.Join(out, "events.jsonl"), []byte(`{"t":1,"kind":"llm","text":"on it"}`+"\n"), 0o644)
	(&runlog.Collector{DB: pool, RunDir: dir}).Once(ctx)
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.log_lines WHERE run_id=$1 AND kind='a' AND text='on it'`, run).Scan(&n)
	if n != 1 {
		t.Fatalf("a chat run's line was not collected: %d", n)
	}
	// its session is deleted: nothing more is collected
	pool.Exec(ctx, `UPDATE ao.runs SET log_deleted_at=now() WHERE id=$1`, run)
	pool.Exec(ctx, `DELETE FROM ao.log_lines WHERE run_id=$1`, run)
	os.WriteFile(filepath.Join(out, "events.jsonl"), []byte(`{"t":1,"kind":"llm","text":"on it"}`+"\n"+`{"t":2,"kind":"llm","text":"more"}`+"\n"), 0o644)
	(&runlog.Collector{DB: pool, RunDir: dir}).Once(ctx)
	if pool.QueryRow(ctx, `SELECT count(*) FROM ao.log_lines WHERE run_id=$1`, run).Scan(&n); n != 0 {
		t.Errorf("%d lines collected after the log was deleted", n)
	}
}

// A line longer than one read does not stop the log: it is one truncated row, its rest is skipped up to its newline (also when it arrives in two writes), and the next line follows.
func TestCollectorGoesPastALineLongerThanOneRead(t *testing.T) {
	for _, split := range []bool{false, true} {
		name := "one write"
		if split {
			name = "two writes"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			pool, err := store.Open(ctx, dbtest.New(t))
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
				t.Fatal(err)
			}
			run, _, err := dbtest.InsertRun(ctx, pool, "runlog-long", "rw", "placeholder", 92)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			out := filepath.Join(dir, "runlog-long", "outbox")
			os.MkdirAll(out, 0o755)
			f := filepath.Join(out, "events.jsonl")
			write := func(s string) {
				fh, _ := os.OpenFile(f, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
				fh.WriteString(s)
				fh.Close()
			}
			c := &runlog.Collector{DB: pool, RunDir: dir}
			head := "HEAD" + strings.Repeat("x", 300<<10-4)
			tail := "TAILMARK"
			normal := `{"t":2,"kind":"llm","text":"after"}` + "\n"
			if split {
				write(head)
				c.Once(ctx)
				write(tail + "\n" + normal)
			} else {
				write(head + tail + "\n" + normal)
			}
			for i := 0; i < 4; i++ {
				c.Once(ctx)
			}
			r, err := pool.Query(ctx, `SELECT kind, text FROM ao.log_lines WHERE run_id=$1 ORDER BY seq`, run)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			var kinds, texts []string
			for r.Next() {
				var k, x string
				r.Scan(&k, &x)
				kinds, texts = append(kinds, k), append(texts, x)
			}
			if len(texts) != 2 {
				t.Fatalf("want 2 rows, got %d", len(texts))
			}
			if !strings.HasPrefix(texts[0], "HEAD") || !strings.HasSuffix(texts[0], "...") || utf8.RuneCountInString(texts[0]) > 2000+3 || strings.Contains(texts[0], "TAILMARK") {
				t.Fatalf("row 1 is the long line's start with the marker: %d runes", utf8.RuneCountInString(texts[0]))
			}
			if kinds[1] != "a" || texts[1] != "after" {
				t.Fatalf("row 2 whole: %v %q", kinds[1], texts[1])
			}
			var off int64
			pool.QueryRow(ctx, `SELECT log_offset FROM ao.runs WHERE id=$1`, run).Scan(&off)
			if st, _ := os.Stat(f); off != st.Size() {
				t.Fatalf("offset %d, file %d", off, st.Size())
			}
		})
	}
}
