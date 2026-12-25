package gitsync

import (
	"context"
	"crypto/rand"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func dirSize(t *testing.T, dir string) (n int64) {
	t.Helper()
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		fi, err := d.Info()
		if err == nil {
			n += fi.Size()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// PAR-135 A1, A2, A5: a repository that holds its history 20 times over gives a copy that holds it once and borrows nothing, and a take-back adds only what is new, also when main has moved
// on the box meanwhile.
func TestACopyAndATakeBackCarryOnlyWhatIsNeeded(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	src := t.TempDir()
	big := make([]byte, 1<<20) // random: the history is 1 MB however it is packed
	rand.Read(big)
	os.WriteFile(filepath.Join(src, "big.bin"), big, 0o644)
	if err := s.Init(ctx, "demo", src); err != nil {
		t.Fatal(err)
	}
	repo, _ := s.Repo("demo")
	other := filepath.Join(t.TempDir(), "other")
	git(t, repo, "clone", "-q", "--no-local", repo, other)
	advance := func(name string) { // main moves on the box
		os.WriteFile(filepath.Join(other, name), []byte(name), 0o644)
		git(t, other, "add", name)
		git(t, other, "commit", "-qm", name)
		bundle := filepath.Join(t.TempDir(), "full.bundle")
		git(t, other, "bundle", "create", bundle, "HEAD", "main")
		git(t, repo, "-c", "fetch.unpackLimit=1", "fetch", "-q", bundle, "main:main") // a full pack each time, as take-backs used to add
	}
	for i := range 20 {
		advance("f" + string(rune('a'+i)))
	}
	if n := dirSize(t, repo); n < 20<<20 {
		t.Fatalf("the repository was to hold 20 full packs, it is %d bytes", n)
	}
	w := workdir(t)
	if _, err := s.Prepare(ctx, "demo", "DEMO-1", w, false); err != nil {
		t.Fatal(err)
	}
	if n := dirSize(t, filepath.Join(w, ".git")); n > 3<<20 {
		t.Fatalf("a new copy of a 1 MB history has a .git of %d bytes", n)
	}
	if _, err := os.Stat(filepath.Join(w, ".git", "objects", "info", "alternates")); err == nil {
		t.Fatal("the copy borrows objects")
	}
	advance("moved-after-prepare")
	for _, name := range []string{"one", "two"} { // a new branch, then one the repository has
		os.WriteFile(filepath.Join(w, name), []byte(name), 0o644)
		git(t, w, "add", name)
		git(t, w, "commit", "-qm", name)
		before := dirSize(t, repo)
		if err := s.TakeBack(ctx, "demo", "DEMO-1", w); err != nil {
			t.Fatal(err)
		}
		if grew := dirSize(t, repo) - before; grew > 100<<10 {
			t.Fatalf("a take-back of one small commit grew the repository by %d bytes", grew)
		}
		if git(t, repo, "rev-parse", "card/DEMO-1") != git(t, w, "rev-parse", "HEAD") {
			t.Fatal("the commit did not arrive")
		}
	}
	git(t, w, "reset", "-q", "--hard", "HEAD~1") // behind what was delivered: nothing new, and still refused
	if err := s.TakeBack(ctx, "demo", "DEMO-1", w); err == nil {
		t.Fatal("a branch reset backwards was taken back without a word")
	}
}

// Nothing committed still makes the card's branch, and neither it nor main need be there for the list of what the repository holds.
func TestATakeBackWithoutMainOrWithNothingNew(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	w := workdir(t)
	if _, err := s.Prepare(ctx, "demo", "DEMO-1", w, false); err != nil {
		t.Fatal(err)
	}
	if err := s.TakeBack(ctx, "demo", "DEMO-1", w); err != nil {
		t.Fatal(err)
	}
	repo, _ := s.Repo("demo")
	if git(t, repo, "rev-parse", "card/DEMO-1") != git(t, repo, "rev-parse", "main") {
		t.Fatal("the branch was to be made at main")
	}
	if err := s.Init(ctx, "empty", ""); err != nil {
		t.Fatal(err)
	}
	w2 := workdir(t)
	if _, err := s.Prepare(ctx, "empty", "E-1", w2, false); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two"} {
		os.WriteFile(filepath.Join(w2, name), []byte(name), 0o644)
		git(t, w2, "add", name)
		git(t, w2, "commit", "-qm", name)
		for range 2 {
			if err := s.TakeBack(ctx, "empty", "E-1", w2); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A commit the repository holds on no branch is not in a clone made by git's transfer; a snapshot of it still works, by a short id too.
func TestASnapshotOfACommitOnNoBranch(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	repo, _ := s.Repo("demo")
	loose := git(t, repo, "commit-tree", "main^{tree}", "-p", "main", "-m", "on no branch")
	for _, rev := range []string{loose, loose[:12]} {
		w := workdir(t)
		if err := s.Snapshot(ctx, "demo", rev, w); err != nil {
			t.Fatal(err)
		}
		if got := git(t, w, "rev-parse", "HEAD"); got != loose {
			t.Fatalf("the tree is at %s, want %s", got, loose)
		}
	}
	err := s.Snapshot(ctx, "demo", strings.Repeat("a", 40), workdir(t))
	if err == nil || !strings.Contains(err.Error(), "does not hold the running version") {
		t.Fatalf("an unknown commit: %v", err)
	}
}
