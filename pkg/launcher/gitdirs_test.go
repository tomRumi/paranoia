package launcher

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// PAR-135 A3, A4: in trash, a merged card's workspaces (its check's too) lose every .git directory and nothing else; a link deletes nothing outside; others keep theirs.
func TestTheGitDirectoriesOfAMergedCardInTrashGo(t *testing.T) {
	run := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	mk := func(p string) string {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	kept := mk(filepath.Join(outside, ".git", "HEAD"))
	day := filepath.Join(run, "trash", time.Now().UTC().Format("2006-01-02"))
	ws := filepath.Join(day, "ws-merged-engineer")
	gone := []string{
		mk(filepath.Join(ws, "work", ".git", "HEAD")),
		mk(filepath.Join(ws, "state", "a", "b", ".git", "objects", "p")),
		mk(filepath.Join(day, "ws-check-merged-deputy", "work", ".git", "HEAD")),
		mk(filepath.Join(day, "ws-merged-reviewer.2", "state", "base", ".git", "HEAD")),
	}
	stay := []string{
		kept,
		mk(filepath.Join(ws, "state", "notes.md")),
		mk(filepath.Join(ws, "state", "home", ".claude", "session.jsonl")),
		mk(filepath.Join(ws, "work", "main.go")),
		mk(filepath.Join(day, "ws-other-engineer", "work", ".git", "HEAD")), // not merged
		mk(filepath.Join(run, "ws-merged-tester", "work", ".git", "HEAD")),  // not in trash (not taken back, or not moved)
	}
	if err := os.Symlink(filepath.Join(outside, ".git"), filepath.Join(ws, "state", ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "state", "out")); err != nil {
		t.Fatal(err)
	}
	os.Chmod(filepath.Join(ws, "state", "a", "b", ".git", "objects"), 0o500)
	os.Chmod(filepath.Join(ws, "state", "a"), 0o500)
	mark := filepath.Join(ws, gitMark)

	acts, err := SweepGitDirs(run, []string{"merged"}, true)
	if err != nil || len(acts) != 3 {
		t.Fatalf("dry: %v %v", acts, err)
	}
	for _, p := range append(gone, stay...) {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("a dry run deleted %s", p)
		}
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a dry run left a mark")
	}
	if acts, err = SweepGitDirs(run, []string{"merged"}, false); err != nil || len(acts) != 3 {
		t.Fatalf("%v %v", acts, err)
	}
	for _, p := range gone {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
	for _, p := range stay {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s is gone", p)
		}
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatal("no mark")
	}
	if acts, err = SweepGitDirs(run, []string{"merged"}, false); err != nil || len(acts) != 0 {
		t.Fatalf("a marked workspace was walked again: %v %v", acts, err)
	}
}
