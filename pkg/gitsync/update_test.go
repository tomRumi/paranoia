package gitsync

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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
		head, base, _, err := s.Update(ctx, "demo", card)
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

// PAR-174 A2, A3: only a merge of main that git makes by itself goes unnamed; a commit's author and message prove nothing.
func TestUnseenNamesEveryCommitButCleanMergesOfMain(t *testing.T) {
	script, _ := filepath.Abs("../../ops/git/gitsync.sh")
	s := &Store{Script: script, Dir: t.TempDir()}
	ctx := context.Background()
	seedProject(t, s)
	repo, _ := s.Repo("demo")
	tree := func(branch string, do func(w string)) string {
		w := filepath.Join(t.TempDir(), "w")
		git(t, repo, "worktree", "add", "-q", "-f", w, branch)
		do(w)
		git(t, repo, "worktree", "remove", "--force", w)
		return git(t, repo, "rev-parse", branch)
	}
	commit := func(branch, file, text, message string) string {
		return tree(branch, func(w string) {
			os.WriteFile(filepath.Join(w, file), []byte(text), 0o644)
			git(t, w, "add", "-A")
			git(t, w, "commit", "-qm", message)
		})
	}
	unseen := func(head, seen string) []string {
		list, err := s.Unseen(ctx, "demo", head, seen)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range list {
			out = append(out, c.Subject)
		}
		slices.Sort(out)
		return out
	}
	want := func(what, head, seen string, subjects ...string) {
		t.Helper()
		if got := unseen(head, seen); !slices.Equal(got, subjects) {
			t.Fatalf("%s: unseen %q, want %q", what, got, subjects)
		}
	}
	git(t, repo, "branch", "card/DEMO-1", "main")
	seen := commit("card/DEMO-1", "mine.txt", "mine\n", "mine")
	want("the commit a step saw", seen, seen)

	for _, file := range []string{"one.txt", "two.txt"} {
		commit("main", file, "theirs\n", file)
		if _, _, _, err := s.Update(ctx, "demo", "DEMO-1"); err != nil {
			t.Fatal(err)
		}
	}
	clean := git(t, repo, "rev-parse", "card/DEMO-1")
	want("main brought in twice", clean, seen)
	want("never seen", clean, "", "Merge main into card/DEMO-1", "Merge main into card/DEMO-1", "mine")

	after := commit("card/DEMO-1", "late.txt", "late\n", "a late commit")
	want("a commit after the test", after, seen, "a late commit")

	commit("main", "three.txt", "theirs\n", "three.txt")
	forged := tree("card/DEMO-1", func(w string) {
		git(t, w, "merge", "-q", "--no-ff", "--no-commit", "main")
		os.WriteFile(filepath.Join(w, "slipped.txt"), []byte("in\n"), 0o644)
		git(t, w, "add", "-A")
		git(t, w, "-c", "user.name=agent_orchestrator", "-c", "user.email=paranoia@localhost", "commit", "-qm", "Merge main into card/DEMO-1")
	})
	want("a merge with a file of its own", forged, after, "Merge main into card/DEMO-1")

	commit("main", "four.txt", "theirs\n", "four.txt")
	hand := tree("card/DEMO-1", func(w string) { git(t, w, "merge", "-q", "--no-ff", "-m", "my own merge of main", "main") })
	want("a hand merge with the tree git would make", hand, forged)

	commit("card/DEMO-1", "notes.txt", "card\n", "card notes")
	resolved := git(t, repo, "rev-parse", "card/DEMO-1")
	commit("main", "notes.txt", "main\n", "main notes")
	solved := tree("card/DEMO-1", func(w string) {
		cmd := exec.Command("git", "-C", w, "-c", "user.name=t", "-c", "user.email=t@t", "merge", "-q", "main")
		if out, _ := cmd.CombinedOutput(); !strings.Contains(string(out), "CONFLICT") {
			t.Fatalf("no conflict to settle: %s", out)
		}
		os.WriteFile(filepath.Join(w, "notes.txt"), []byte("both\n"), 0o644)
		git(t, w, "add", "-A")
		git(t, w, "commit", "-qm", "settled by hand")
	})
	want("a conflict settled by hand", solved, resolved, "settled by hand")

	long := strings.Repeat("é", 5000)
	named := commit("card/DEMO-1", "long.txt", "long\n", long)
	want("a very long subject is cut", named, solved, strings.Repeat("é", 200)+"…")

	silent := func(file string) string {
		return tree("card/DEMO-1", func(w string) {
			os.WriteFile(filepath.Join(w, file), []byte("in\n"), 0o644)
			git(t, w, "add", "-A")
			git(t, w, "commit", "-q", "--allow-empty-message", "-m", "")
		})
	}
	empty := silent("quiet.txt")
	want("a commit with no message", empty, named, "")
	want("one with no message before a named one", commit("card/DEMO-1", "after.txt", "a\n", "after it"), named, "", "after it")

	commit("main", "five.txt", "theirs\n", "five.txt")
	before := git(t, repo, "rev-parse", "card/DEMO-1")
	quiet := tree("card/DEMO-1", func(w string) {
		git(t, w, "merge", "-q", "--no-ff", "--no-commit", "main")
		os.WriteFile(filepath.Join(w, "smuggled.txt"), []byte("in\n"), 0o644)
		git(t, w, "add", "-A")
		git(t, w, "commit", "-q", "--allow-empty-message", "-m", "")
	})
	want("a merge with a file of its own and no message", quiet, before, "")

	git(t, repo, "update-ref", "refs/heads/card/DEMO-1", "main")
	old := git(t, repo, "rev-parse", "main~1")
	want("a branch reset to an older commit of main", old, seen, git(t, repo, "log", "-1", "--format=%s", old))
}

// PAR-174: the helper's script for a read-only run, run here without its container: the clone follows a rewritten branch, and work it alone holds is not reset away.
func TestAReadOnlyPrepareKeepsWorkTheBranchNeverHad(t *testing.T) {
	src, err := os.ReadFile("../../ops/git/gitsync.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(string(src), "\nprepare)\n")
	_, body, _ = strings.Cut(body, "sh -c '\n")
	body, _, ok := strings.Cut(body, "' ;;")
	if !ok {
		t.Fatal("no prepare script found")
	}
	commit := func(w, file string) {
		os.WriteFile(filepath.Join(w, file), []byte(file+"\n"), 0o644)
		git(t, w, "add", "-A")
		git(t, w, "commit", "-qm", file)
	}
	for name, c := range map[string]struct {
		do            func(clone string)
		rewrite, seen bool
	}{
		"a clean clone":                       {func(string) {}, false, true},
		"a clean clone, the branch rewritten": {func(string) {}, true, true},
		"a commit never taken back":           {func(w string) { commit(w, "own.txt") }, false, false},
		"an uncommitted change":               {func(w string) { os.WriteFile(filepath.Join(w, "one.txt"), []byte("half"), 0o644) }, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bare, up, clone := filepath.Join(dir, "b.git"), filepath.Join(dir, "up"), filepath.Join(dir, "clone")
			git(t, dir, "init", "-q", "--bare", "-b", "main", bare)
			git(t, dir, "clone", "-q", bare, up)
			git(t, up, "checkout", "-q", "-B", "main")
			commit(up, "base.txt")
			git(t, up, "checkout", "-q", "-b", "card/X")
			commit(up, "one.txt")
			git(t, up, "push", "-q", "origin", "main", "card/X")
			git(t, dir, "clone", "-q", "-b", "card/X", bare, clone)
			c.do(clone)
			if c.rewrite {
				git(t, up, "reset", "-q", "--hard", "main")
			}
			commit(up, "two.txt")
			git(t, up, "push", "-q", "-f", "origin", "card/X")

			sh := exec.Command("sh", "-c", strings.NewReplacer("cd /work", "cd "+clone, "/repo", bare, "/tmp/err", filepath.Join(dir, "err")).Replace(body))
			sh.Env = append(os.Environ(), "B=card/X", "RO=ro", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
			out, _ := sh.Output()
			tip := git(t, up, "rev-parse", "HEAD")
			if c.seen {
				if strings.TrimSpace(string(out)) != tip || git(t, clone, "rev-parse", "HEAD") != tip {
					t.Fatalf("printed %q, want the branch's %s", out, tip)
				}
				return
			}
			if strings.Contains(string(out), tip) {
				t.Fatalf("printed %q although the clone holds other work", out)
			}
			if name == "a commit never taken back" && git(t, clone, "log", "--format=%s", "--grep=^own.txt$") == "" {
				t.Fatal("the clone's commit is gone")
			}
			if name == "an uncommitted change" && !strings.Contains(git(t, clone, "diff"), "half") {
				t.Fatal("the clone's change is gone")
			}
		})
	}
}

// PAR-214 A8: a merge rule (.gitattributes) counts when main holds it, for update and for what a reviewer has not seen; a rule only the card's branch holds does not.
func TestUpdateReadsTheMergeRulesOfMain(t *testing.T) {
	script, _ := filepath.Abs("../../ops/git/gitsync.sh")
	ctx := context.Background()
	for _, c := range []struct {
		name, ruleOn string
		merges       bool
	}{{"the rule on main", "main", true}, {"the rule only on the card's branch", "card/DEMO-1", false}, {"no rule", "", false}} {
		t.Run(c.name, func(t *testing.T) {
			s := &Store{Script: script, Dir: t.TempDir()}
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
			commit("main", "list.txt", "one\n")
			git(t, repo, "branch", "card/DEMO-1", "main")
			if c.ruleOn != "" {
				commit(c.ruleOn, ".gitattributes", "list.txt merge=union\n")
			}
			seen := commit("card/DEMO-1", "list.txt", "one\ncard\n")
			commit("main", "list.txt", "one\nmain\n")
			head, _, _, err := s.Update(ctx, "demo", "DEMO-1")
			if !c.merges {
				var conflict *BaseConflictError
				if !errors.As(err, &conflict) || !slices.Equal(conflict.Files, []string{"list.txt"}) {
					t.Fatalf("want a conflict in list.txt, got %q %v", head, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := git(t, repo, "show", head+":list.txt"); !strings.Contains(got, "card") || !strings.Contains(got, "main") {
				t.Fatalf("a side is lost: %q", got)
			}
			unseen, err := s.Unseen(ctx, "demo", head, seen)
			if err != nil || len(unseen) != 0 {
				t.Fatalf("the merge of main is clean by main's rules, yet unseen: %v %v", unseen, err)
			}
		})
	}
}
