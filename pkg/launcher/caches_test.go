package launcher

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

var caches = []string{"state/go/cache/ab/e", "state/go/tmp/t", "state/home/.cache/go-build/e", "state/home/go/pkg/mod/m@v1/f.go", "state/ui/ao"}
var kept = []string{"work/f", "state/session", "state/home/.claude/projects/p/s.jsonl", "state/pi/sessions/s", "state/home/go/bin/tool"}

func fill(t *testing.T, root, ws string) {
	t.Helper()
	for _, p := range append(append([]string{}, caches...), kept...) {
		mkTree(t, root, filepath.Join(ws, p))
	}
}

func gone(t *testing.T, root, ws string) {
	t.Helper()
	for _, p := range []string{"state/go", "state/home/.cache", "state/home/go/pkg/mod", "state/ui"} {
		if onDisk(root, filepath.Join(ws, p)) {
			t.Errorf("%s/%s is still there", ws, p)
		}
	}
	for _, p := range kept {
		if !onDisk(root, filepath.Join(ws, p)) {
			t.Errorf("%s/%s is gone", ws, p)
		}
	}
}

func today() string { return filepath.Join("trash", time.Now().UTC().Format("2006-01-02")) }

// PAR-82 A1, A2: a Done card's caches are deleted and the rest goes to trash; an open card keeps its caches.
func TestADoneCardsCachesAreDeletedAndAnOpenCardsStay(t *testing.T) {
	root := t.TempDir()
	done, open, held := "ws-"+uidA+"-engineer", "ws-"+uidB+"-engineer", "ws-"+uidA+"-tester"
	for _, ws := range []string{done, open, held} {
		fill(t, root, ws)
	}
	untaken := map[string]bool{held: true}
	if _, err := SweepWorkspaces(root, []string{uidA}, untaken, nil, time.Now(), true); err != nil {
		t.Fatal(err)
	}
	if !onDisk(root, done+"/state/go/cache/ab/e") || !onDisk(root, held+"/state/ui/ao") {
		t.Fatal("a dry run deleted a cache")
	}
	if _, err := SweepWorkspaces(root, []string{uidA}, untaken, nil, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	gone(t, root, filepath.Join(today(), done))
	gone(t, root, held) // its work is not taken back: it stays, without its caches
	for _, p := range caches {
		if !onDisk(root, filepath.Join(open, p)) {
			t.Errorf("the open card lost %s", p)
		}
	}
	if acts, _ := SweepWorkspaces(root, []string{uidA}, untaken, nil, time.Now(), false); len(acts) != 1 {
		t.Errorf("a second sweep must only report the workspace that stays: %v", acts)
	}
}

// PAR-82 A3: a link as a cache directory, or as a parent of one, deletes nothing, inside the workspace or outside it.
func TestALinkInPlaceOfACacheDeletesNothing(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	ws := "ws-" + uidA + "-engineer"
	mkTree(t, root, ws+"/work/.cache/w", ws+"/work/go/pkg/mod/w", ws+"/state/real", ws+"/state/go/cache/e")
	mkTree(t, outside, "o")
	for link, to := range map[string]string{"state/ui": outside, "state/home": "../work"} {
		if err := os.Symlink(to, filepath.Join(root, ws, link)); err != nil {
			t.Fatal(err)
		}
	}
	other := "ws-" + uidA + "-tester"
	mkTree(t, root, other+"/work/go/w")
	os.Symlink("work", filepath.Join(root, other, "state"))
	if _, err := SweepWorkspaces(root, []string{uidA}, nil, nil, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(today(), ws)
	if onDisk(root, moved+"/state/go") {
		t.Error("the real cache beside the links is still there")
	}
	for _, p := range []string{moved + "/work/.cache/w", moved + "/work/go/pkg/mod/w", filepath.Join(today(), other, "work/go/w")} {
		if !onDisk(root, p) {
			t.Errorf("%s was deleted through a link", p)
		}
	}
	if !onDisk(outside, "o") {
		t.Error("a file outside the run directory was deleted")
	}
}

// readOnly makes a tree as Go's module cache is: files 0444 in directories 0555.
func readOnly(t *testing.T, dir string) {
	t.Helper()
	mkTree(t, dir, "m@v1/sub/f.go")
	for _, p := range []string{"m@v1/sub/f.go", "m@v1/sub", "m@v1", "."} {
		mode := os.FileMode(0o555)
		if filepath.Ext(p) == ".go" {
			mode = 0o444
		}
		if err := os.Chmod(filepath.Join(dir, p), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { // so that a failing test can still remove its directory
		for _, p := range []string{".", "m@v1", "m@v1/sub"} {
			os.Chmod(filepath.Join(dir, p), 0o700)
		}
	})
}

// PAR-82 A4: a cache with read-only files and directories is deleted too.
func TestAReadOnlyCacheIsDeleted(t *testing.T) {
	root := t.TempDir()
	ws := "ws-" + uidA + "-engineer"
	mkTree(t, root, ws+"/work/f")
	readOnly(t, filepath.Join(root, ws, "state/home/go/pkg/mod"))
	if _, err := SweepWorkspaces(root, []string{uidA}, nil, nil, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if onDisk(root, filepath.Join(today(), ws, "state/home/go/pkg/mod")) {
		t.Error("the read-only cache is still there")
	}
}

// PAR-82: workspaces already in trash lose their caches and keep the rest; the 14-day wipe also removes read-only directories.
func TestTrashLosesItsCachesAndIsWiped(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(today(), "ws-"+uidA+"-engineer.2")
	fill(t, root, ws)
	mkTree(t, root, today()+"/ao-card-x/state/ui/f")
	readOnly(t, filepath.Join(root, "trash/2026-01-01/ws-x/work/ro"))
	if _, err := SweepWorkspaces(root, nil, nil, nil, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	gone(t, root, ws)
	if !onDisk(root, today()+"/ao-card-x/state/ui/f") {
		t.Error("a run directory in trash was touched")
	}
	if onDisk(root, "trash/2026-01-01") {
		t.Error("the old trash is not wiped")
	}
}

// PAR-82: a check workspace of a Done card goes to trash without its caches.
func TestAnOwnerlessWorkspaceLosesItsCaches(t *testing.T) {
	root := t.TempDir()
	ws := "ws-check-" + uidA + "-deputy-owner"
	fill(t, root, ws)
	o := Owners{Cards: map[string]bool{uidA: true}, Done: map[string]bool{uidA: true}, Busy: map[string]bool{}}
	if _, err := SweepOwnerlessWorkspaces(root, dirs(root), o, nil, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	gone(t, root, filepath.Join(today(), ws))
}
