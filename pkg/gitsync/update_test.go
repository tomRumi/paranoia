package gitsync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// PAR-57 A5: main is brought into the card's branch on the bare repository (no helper, so no image is needed): behind, up to date, nothing beyond main, and a conflict.
func TestUpdateBringsMainIntoTheCardsBranch(t *testing.T) {
	script, _ := filepath.Abs("../../ops/git/gitsync.sh")
	s := &Store{Script: script, Dir: t.TempDir()}
	ctx := context.Background()
	seedProject(t, s)
	repo, _ := s.Repo("demo")
	commit := func(branch, file, text string) string {
		w := filepath.Join(t.TempDir(), "w")
		git(t, repo, "worktree", "add", "-q", "-f", w, branch)
		os.WriteFile(filepath.Join(w, file), []byte(text), 0o644)
		git(t, w, "add", "-A")
		git(t, w, "commit", "-qm", file)
		git(t, repo, "worktree", "remove", "--force", w)
		return git(t, repo, "rev-parse", branch)
	}
	brought := ""
	update := func(card string) (string, error) {
		head, base, err := s.Update(ctx, "demo", card)
		brought = base
		return head, err
	}

	if head, err := update("DEMO-1"); head != "" || err != nil {
		t.Fatalf("no branch: %q %v", head, err)
	}
	git(t, repo, "branch", "card/DEMO-1", "main")
	if head, err := update("DEMO-1"); head != "" || err != nil {
		t.Fatalf("nothing beyond main: %q %v", head, err)
	}
	own := commit("card/DEMO-1", "mine.txt", "mine\n")
	if head, err := update("DEMO-1"); head != own || brought != "" || err != nil {
		t.Fatalf("up to date: %q %v, want %s", head, err, own)
	}
	base := commit("main", "other.txt", "theirs\n")
	head, err := update("DEMO-1")
	if err != nil || head == own || head != git(t, repo, "rev-parse", "card/DEMO-1") {
		t.Fatalf("behind: %q %v", head, err)
	}
	if got := git(t, repo, "rev-list", "--parents", "-1", head); got != head+" "+own+" "+base {
		t.Fatalf("parents: %s", got)
	}
	if brought != base {
		t.Fatalf("brought in: %q, want %s", brought, base)
	}
	if again, err := update("DEMO-1"); again != head || brought != base || err != nil { // a push that failed is tried again: the merge is still said
		t.Fatalf("again: %q %q %v", again, brought, err)
	}
	commit("card/DEMO-1", "a file.txt", "card\n")
	before := commit("card/DEMO-1", "notes.txt", "card's line\n")
	commit("main", "notes.txt", "main's line\n")
	commit("main", "a file.txt", "main\n")
	_, err = update("DEMO-1")
	var c *BaseConflictError
	if !errors.As(err, &c) {
		t.Fatalf("conflict: %v", err)
	}
	if !slices.Equal(c.Files, []string{"a file.txt", "notes.txt"}) {
		t.Fatalf("files: %q", c.Files)
	}
	if git(t, repo, "rev-parse", "card/DEMO-1") != before {
		t.Fatal("a conflict must leave the branch as it was")
	}
}
