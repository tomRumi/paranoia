package gitsync

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// standIn is a project and an agent copy of it with one commit on the card's branch, with podman stood in (lock_test.go), so this runs without the helper image.
func standIn(t *testing.T) (*Store, string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(podmanStandIn), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	script, _ := filepath.Abs("../../ops/git/gitsync.sh")
	s := &Store{Script: script, Dir: t.TempDir(), Image: "unused"}
	seedProject(t, s)
	w := workdir(t)
	if _, err := s.Prepare(context.Background(), "demo", "DEMO-9", w, false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(w, "notes.txt"), []byte("committed\n"), 0o644)
	git(t, w, "commit", "-qam", "work")
	return s, w
}

// PAR-30: a clean filter of the agent's own .git runs in the helper at `git status` and can write all of the helper's output folder. The host must read no file of the server for it.
func TestAPlantedFilterCannotMakeTheHostReadItsOwnFiles(t *testing.T) {
	s, w := standIn(t)
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("HOST-ONLY-SECRET\n"), 0o444)
	mark := filepath.Join(t.TempDir(), "filter-ran")
	os.WriteFile(filepath.Join(w, ".git", "info", "attributes"), []byte("* filter=x\n"), 0o644)
	git(t, w, "config", "filter.x.clean", "touch "+mark+`; ln -sfn `+secret+` "$HELPER_OUT/left"; cat`)
	os.WriteFile(filepath.Join(w, "notes.txt"), []byte("committeD\n"), 0o644)

	left, err := s.TakeBackCommitted(context.Background(), "demo", "DEMO-9", w)
	if _, e := os.Stat(mark); e != nil {
		t.Fatal("the planted filter did not run: the test would prove nothing")
	}
	if strings.Contains(left, "HOST-ONLY") || (err != nil && strings.Contains(err.Error(), "HOST-ONLY")) {
		t.Fatalf("a file of the host was read: %q %v", left, err)
	}
	if err != nil || !strings.Contains(left, "notes.txt") {
		t.Fatalf("what is left is not said: %q %v", left, err)
	}
}

// What a process left in the helper could put in the bundle's place: a link, or a file that sends git to another repository. Neither is fetched from.
func TestTheHostFetchesOnlyFromABundleOfItsOwn(t *testing.T) {
	s, w := standIn(t)
	other := filepath.Join(t.TempDir(), "other")
	os.MkdirAll(other, 0o755)
	git(t, other, "init", "-q", "-b", "card/DEMO-9")
	os.WriteFile(filepath.Join(other, "theirs.txt"), []byte("of another project\n"), 0o644)
	git(t, other, "add", "theirs.txt")
	git(t, other, "commit", "-qm", "theirs")
	repo, _ := s.Repo("demo")
	for name, after := range map[string]string{
		"a file naming another repository": `printf 'gitdir: ` + other + `/.git\n' >"$out/x.bundle"`,
		"a link to another repository":     `rm -f "$out/x.bundle"; ln -s ` + other + `/.git "$out/x.bundle"`,
	} {
		t.Setenv("STANDIN_AFTER", `[ -z "${in:-}" ] || { `+after+`; }`)
		if err := s.TakeBack(context.Background(), "demo", "DEMO-9", w); err == nil {
			t.Errorf("%s: the take-back ran from it", name)
		}
		if got := git(t, repo, "for-each-ref", "--format=%(refname)"); strings.Contains(got, "card/DEMO-9") {
			t.Errorf("%s: %s", name, git(t, repo, "ls-tree", "--name-only", "card/DEMO-9"))
		}
	}
}
