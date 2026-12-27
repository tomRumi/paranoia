package gitsync

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func isThere(p string) bool { _, err := os.Lstat(p); return err == nil }

func dirs(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, n := range names {
		if err := os.MkdirAll(filepath.Join(root, n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// PAR-230: a deleted project's copies leave their places at once, and the next sweep removes them; twice the same name collides with nothing.
func TestRetireMovesBothCopiesAsideAndTheSweepRemovesThem(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	none := func() (map[string]bool, error) { return map[string]bool{}, nil }
	for range 2 {
		dirs(t, s.Dir, "shop.git/objects", "shop.git.new", "view/shop.git")
		moved, err := s.Retire(context.Background(), "shop")
		if err != nil || !moved {
			t.Fatalf("moved %v, %v", moved, err)
		}
		for _, p := range []string{"shop.git", "shop.git.new", "view/shop.git"} {
			if isThere(filepath.Join(s.Dir, p)) {
				t.Fatalf("%s is still in place", p)
			}
		}
	}
	if moved, err := s.Retire(context.Background(), "shop"); err != nil || moved {
		t.Fatalf("nothing left: moved %v, %v", moved, err)
	}
	if aside, _ := os.ReadDir(filepath.Join(s.Dir, gone)); len(aside) != 4 {
		t.Fatalf("want 4 moved copies, got %d", len(aside))
	}
	if _, err := s.SweepCopies(none, t.TempDir(), time.Hour, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if aside, _ := os.ReadDir(filepath.Join(s.Dir, gone)); len(aside) != 0 {
		t.Fatalf("the sweep left %d", len(aside))
	}
}

// PAR-230 A2, A4: copies of no project older than a day go to trash (also the restore case: never removed at once); those of a project stay; one that cannot be removed does not stop
// the others and is removed by the next sweep.
func TestTheSweepOfCopiesKeepsProjectsAndGoesOnAfterAFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes what a folder's mode forbids")
	}
	s := &Store{Dir: t.TempDir()}
	trash := t.TempDir()
	dirs(t, s.Dir, "kept.git", "view/kept.git", "left.git", "view/left.git", "young.git", gone+"/a-stuck/in/x", gone+"/b-free/x", "not-a-copy")
	old := time.Now().Add(-48 * time.Hour)
	for _, p := range []string{"kept.git", "view/kept.git", "left.git", "view/left.git", "not-a-copy"} {
		os.Chtimes(filepath.Join(s.Dir, p), old, old)
	}
	stuck := filepath.Join(s.Dir, gone, "a-stuck", "in")
	os.Chmod(stuck, 0o500)
	t.Cleanup(func() { os.Chmod(stuck, 0o700) })
	projects := func() (map[string]bool, error) { return map[string]bool{"kept": true}, nil }

	if acts, err := s.SweepCopies(projects, trash, 24*time.Hour, time.Now(), true); err != nil || len(acts) != 4 || !isThere(filepath.Join(s.Dir, "left.git")) {
		t.Fatalf("a dry run: %q %v", acts, err)
	}
	_, err := s.SweepCopies(projects, trash, 24*time.Hour, time.Now(), false)
	if err == nil {
		t.Fatal("the stuck copy is not reported")
	}
	for p, want := range map[string]bool{"kept.git": true, "view/kept.git": true, "young.git": true, "not-a-copy": true, "left.git": false, "view/left.git": false, gone + "/b-free": false, gone + "/a-stuck": true} {
		if isThere(filepath.Join(s.Dir, p)) != want {
			t.Errorf("%s: there %v, want %v", p, !want, want)
		}
	}
	for _, p := range []string{"git-left.git", "git-view-left.git"} {
		if !isThere(filepath.Join(trash, p)) {
			t.Errorf("%s is not in trash", p)
		}
	}
	os.Chmod(stuck, 0o700)
	if _, err := s.SweepCopies(projects, trash, 24*time.Hour, time.Now(), false); err != nil || isThere(filepath.Join(s.Dir, gone, "a-stuck")) {
		t.Fatalf("the next sweep: %v", err)
	}
}
