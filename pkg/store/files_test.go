package store_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// PAR-230 A3 and the restore case: a stored file nothing refers to goes to trash once it is older than a day, with its row or without one (a database restored from an older backup);
// a file a card or a message still refers to stays, as do a young one and one not named by its hash. A file stored again counts as new.
func TestSweepFilesTakesOnlyWhatNothingRefersTo(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var actor, wf int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','u') RETURNING id`).Scan(&actor)
	pool.QueryRow(ctx, `INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template') RETURNING id`).Scan(&wf)
	dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) VALUES ('p','P','x',$1) RETURNING id`, wf)
	s := &store.Cards{DB: pool, Files: t.TempDir(), MaxFile: 1 << 20}
	key, err := s.CreateCard(ctx, store.NewCard{Project: "p", Title: "t", By: 1})
	if err != nil {
		t.Fatal(err)
	}
	sumOf := func(art int64) (sum string) {
		if err := pool.QueryRow(ctx, `SELECT sha256 FROM ao.artifacts WHERE id=$1`, art).Scan(&sum); err != nil {
			t.Fatal(err)
		}
		return sum
	}
	if _, err := s.AttachDetected(ctx, key, "kept.txt", "", strings.NewReader("on a card"), 1); err != nil {
		t.Fatal(err)
	}
	var kept string
	pool.QueryRow(ctx, `SELECT sha256 FROM ao.artifacts`).Scan(&kept)
	put := func(tail string) string {
		art, _, err := s.PutImage(ctx, "a.png", bytes.NewReader(append(append([]byte{}, png1x1...), tail...)))
		if err != nil {
			t.Fatal(err)
		}
		return sumOf(art)
	}
	lost, again := put("lost"), put("again")
	rowless := strings.Repeat("ab", 32)
	for _, p := range []string{s.Path(rowless), filepath.Join(s.Files, "ab", "up-123")} {
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, p := range []string{s.Path(kept), s.Path(lost), s.Path(again), s.Path(rowless), filepath.Join(s.Files, "ab", "up-123")} {
		os.Chtimes(p, old, old)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.artifacts SET created_at=$1`, old); err != nil {
		t.Fatal(err)
	}
	put("again")
	young := put("young")
	there := func(p string) bool { _, err := os.Stat(p); return err == nil }
	trash := t.TempDir()

	if acts, err := s.SweepFiles(ctx, trash, 24*time.Hour, time.Now(), true); err != nil || len(acts) != 2 || !there(s.Path(lost)) {
		t.Fatalf("a dry run: %q %v", acts, err)
	}
	if acts, err := s.SweepFiles(ctx, trash, 24*time.Hour, time.Now(), false); err != nil || len(acts) != 2 {
		t.Fatalf("the sweep: %q %v", acts, err)
	}
	for _, sum := range []string{lost, rowless} {
		if there(s.Path(sum)) || !there(filepath.Join(trash, "file-"+sum)) {
			t.Errorf("%s is not in trash", sum)
		}
	}
	for _, p := range []string{s.Path(kept), s.Path(again), s.Path(young), filepath.Join(s.Files, "ab", "up-123")} {
		if !there(p) {
			t.Errorf("%s is gone", p)
		}
	}
	var rows, queued int
	pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM ao.artifacts), (SELECT count(*) FROM ao.file_trash)`).Scan(&rows, &queued)
	if rows != 3 || queued != 0 {
		t.Errorf("rows %d, want 3; queued %d, want 0", rows, queued)
	}
}
