package gitsync

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests run the real script with real podman and the CI user's tool image (AO_TEST_GIT_IMAGE, as the skills take-back test); without an image they skip unless AO_REQUIRE_GIT_IMAGE=1
// (the M5.3 item sets it, so a missing image is a failure there and not a silent pass). The TEST itself plays the agents with host git in directories it made: test code, not the product.

func store(t *testing.T) *Store {
	t.Helper()
	img := os.Getenv("AO_TEST_GIT_IMAGE")
	if img == "" {
		if os.Getenv("AO_REQUIRE_GIT_IMAGE") == "1" {
			t.Fatal("AO_TEST_GIT_IMAGE is not set: the M5.3 item requires the git helper image")
		}
		t.Skip("no git helper image")
	}
	script, _ := filepath.Abs("../../ops/git/gitsync.sh")
	return &Store{Script: script, Dir: t.TempDir(), Image: img}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "core.hooksPath=/dev/null", "-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func seedProject(t *testing.T, s *Store) {
	t.Helper()
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "notes.txt"), []byte("first line\n"), 0o644)
	if err := s.Init(context.Background(), "demo", src); err != nil {
		t.Fatal(err)
	}
	if err := s.Init(context.Background(), "demo", src); err != nil { // idempotent
		t.Fatal(err)
	}
}

func workdir(t *testing.T) string {
	d := filepath.Join(t.TempDir(), "work")
	os.MkdirAll(d, 0o777)
	os.Chmod(d, 0o777)
	return d
}

// M5.3: the engineer's commit reaches the reviewer's own clone through the bare repository, and only through it.
func TestTheReviewerReadsWhatTheEngineerCommittedInItsOwnCopy(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	eng, rev := workdir(t), workdir(t)
	if _, err := s.Prepare(ctx, "demo", "DEMO-1", eng, false); err != nil {
		t.Fatal(err)
	}
	if b := git(t, eng, "rev-parse", "--abbrev-ref", "HEAD"); b != "card/DEMO-1" {
		t.Fatalf("the engineer's clone is on %q, want the card's branch", b)
	}
	os.WriteFile(filepath.Join(eng, "notes.txt"), []byte("first line\nthe engineer's change\n"), 0o644)
	git(t, eng, "commit", "-qam", "engineer: change")
	if err := s.TakeBack(ctx, "demo", "DEMO-1", eng); err != nil {
		t.Fatal(err)
	}
	repo, _ := s.Repo("demo")
	if got := git(t, repo, "log", "-1", "--format=%s", "card/DEMO-1"); got != "engineer: change" {
		t.Fatalf("the bare repository's card branch is at %q", got)
	}
	if git(t, repo, "rev-parse", "main") == git(t, repo, "rev-parse", "card/DEMO-1") {
		t.Fatal("main must not move: only the card's branch is taken")
	}
	if _, err := s.Prepare(ctx, "demo", "DEMO-1", rev, false); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(rev, "notes.txt"))
	if !strings.Contains(string(b), "the engineer's change") {
		t.Fatalf("the reviewer's own copy does not hold the engineer's commit: %q", b)
	}
	// a second round: the engineer commits again, the reviewer's clone follows by a fast-forward
	os.WriteFile(filepath.Join(eng, "more.txt"), []byte("x\n"), 0o644)
	git(t, eng, "add", "more.txt")
	git(t, eng, "commit", "-qm", "engineer: second")
	if err := s.TakeBack(ctx, "demo", "DEMO-1", eng); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prepare(ctx, "demo", "DEMO-1", rev, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rev, "more.txt")); err != nil {
		t.Fatal("the reviewer's clone did not follow the second round")
	}
	t.Run("the prepared clone holds the main the host has now", preparedCloneHoldsTheMainTheHostHasNow)
	t.Run("a repository with no main is prepared all the same", aRepositoryWithNoMainIsPreparedAllTheSame)
}

// A conflict stops the wake and names the files; nothing is merged half way.
func TestAConflictBlocksAndNamesTheFiles(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	a, b := workdir(t), workdir(t)
	for _, w := range []string{a, b} {
		if _, err := s.Prepare(ctx, "demo", "DEMO-2", w, false); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(a, "notes.txt"), []byte("A's version\n"), 0o644)
	git(t, a, "commit", "-qam", "a")
	if err := s.TakeBack(ctx, "demo", "DEMO-2", a); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(b, "notes.txt"), []byte("B's version\n"), 0o644)
	git(t, b, "commit", "-qam", "b")
	_, err := s.Prepare(ctx, "demo", "DEMO-2", b, false)
	var ce *ConflictError
	if !errors.As(err, &ce) || len(ce.Files) != 1 || ce.Files[0] != "notes.txt" {
		t.Fatalf("want a conflict naming notes.txt, got %v", err)
	}
	if st := git(t, b, "status", "--porcelain"); st != "" {
		t.Fatalf("a refused merge must leave the clone clean, got %q", st)
	}
	if got, _ := os.ReadFile(filepath.Join(b, "notes.txt")); string(got) != "B's version\n" {
		t.Fatalf("the agent's own work was changed: %q", got)
	}
}

// T-SEC (design 9.4): a hostile /work/.git (a pre-push hook, core.fsmonitor, core.sshCommand, a symlink out) has no effect on the host: whatever runs, runs in the helper, and the one ref taken
// from the bundle is the card's.
func TestAHostileDotGitHasNoEffectOnTheHost(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	w := workdir(t)
	if _, err := s.Prepare(ctx, "demo", "DEMO-3", w, false); err != nil {
		t.Fatal(err)
	}
	mark := filepath.Join(t.TempDir(), "host-was-reached")
	evil := filepath.Join(w, "evil.sh")
	os.WriteFile(evil, []byte("#!/bin/sh\ntouch "+mark+"\n"), 0o755)
	for _, h := range []string{"pre-push", "pre-commit", "post-checkout", "post-merge", "reference-transaction"} {
		os.MkdirAll(filepath.Join(w, ".git", "hooks"), 0o755)
		os.WriteFile(filepath.Join(w, ".git", "hooks", h), []byte("#!/bin/sh\ntouch "+mark+"\n"), 0o755)
	}
	cfg, _ := os.OpenFile(filepath.Join(w, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0o644)
	cfg.WriteString("[core]\n\tfsmonitor = " + evil + "\n\tsshCommand = " + evil + "\n\thooksPath = " + filepath.Join(w, ".git", "hooks") + "\n[alias]\n\tbundle = !touch " + mark + "\n")
	cfg.Close()
	os.Symlink("/etc/passwd", filepath.Join(w, "link-out"))
	os.WriteFile(filepath.Join(w, "notes.txt"), []byte("work\n"), 0o644)
	git(t, w, "-c", "core.fsmonitor=false", "add", "-A")
	git(t, w, "-c", "core.fsmonitor=false", "commit", "-qm", "hostile")
	// the agent also makes a second branch and moves main: neither may be taken
	git(t, w, "-c", "core.fsmonitor=false", "branch", "-f", "main")
	git(t, w, "-c", "core.fsmonitor=false", "branch", "extra")
	// the control: the plant is live. A plain git on the host in this tree DOES run the fsmonitor (so the absence of the marker below means something).
	exec.Command("git", "-c", "safe.directory=*", "-C", w, "status", "--porcelain").Run()
	if _, err := os.Stat(mark); err != nil {
		t.Fatal("the planted fsmonitor does not run under host git: the test would prove nothing")
	}
	os.Remove(mark)
	repo, _ := s.Repo("demo")
	mainBefore := git(t, repo, "rev-parse", "main")
	if err := s.TakeBack(ctx, "demo", "DEMO-3", w); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prepare(ctx, "demo", "DEMO-3", w, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a hook, fsmonitor, ssh command or alias of the planted .git ran on the HOST")
	}
	if git(t, repo, "rev-parse", "main") != mainBefore {
		t.Fatal("main moved: more than the card's ref was taken")
	}
	if out := git(t, repo, "for-each-ref", "--format=%(refname)"); strings.Contains(out, "extra") {
		t.Fatalf("a second branch of the agent reached the repository: %s", out)
	}
	if out := git(t, repo, "ls-tree", "-r", "--name-only", "card/DEMO-3"); strings.Contains(out, "passwd") && !strings.Contains(out, "link-out") {
		t.Fatalf("unexpected content: %s", out)
	}
	if out := git(t, repo, "show", "card/DEMO-3:link-out"); strings.Contains(out, "root:") {
		t.Fatalf("the symlink was followed: the content of /etc/passwd is in the repository")
	}
}

func TestAProjectWithoutARepositoryHasScratchWork(t *testing.T) {
	s := &Store{Script: "/nonexistent", Dir: t.TempDir(), Image: "x"}
	if _, ok := s.Repo("nothing"); ok {
		t.Fatal("no repository exists")
	}
	if _, err := s.Prepare(context.Background(), "nothing", "N-1", t.TempDir(), false); err != nil {
		t.Fatalf("a project with no repository needs no git: %v", err)
	}
	if err := s.TakeBack(context.Background(), "nothing", "N-1", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Repo("../etc"); ok {
		t.Fatal("a name that is not a slug named a repository")
	}
}

// F1 (independent review): a step of the script that failed used to be read as a state of the world. Each of these is a failure the engine must hear about (a take-back that is not
// done blocks the card; a prepare that is not done does not start the wake), and each used to pass.

// A clone that cannot be made is an error. It used to become an empty repository of the agent's own, which then "started" the branch from nothing.
func TestAFailedCloneIsAnErrorNotAnEmptyRepository(t *testing.T) {
	s := store(t)
	seedProject(t, s)
	w := workdir(t)
	os.WriteFile(filepath.Join(w, "stray.txt"), []byte("not a clone\n"), 0o644) // git cannot clone into a directory that holds files
	_, err := s.Prepare(context.Background(), "demo", "DEMO-4", w, false)
	if err == nil || !strings.Contains(err.Error(), "cannot clone") {
		t.Fatalf("a failed clone must be an error that says so, got %v", err)
	}
	if _, serr := os.Stat(filepath.Join(w, ".git")); serr == nil {
		t.Fatal("an empty repository was made in place of the clone")
	}
}

// A repository that cannot be read is not "no branch yet": only git's own "no such ref" answer starts a branch.
func TestARepositoryThatCannotBeReadIsNotNoBranchYet(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	w := workdir(t)
	if _, err := s.Prepare(ctx, "demo", "DEMO-5", w, false); err != nil {
		t.Fatal(err)
	}
	repo, _ := s.Repo("demo")
	os.WriteFile(filepath.Join(repo, "config"), []byte("[core\n\tbroken"), 0o644) // git refuses to read this repository
	_, err := s.Prepare(ctx, "demo", "DEMO-5", w, false)
	if err == nil || !strings.Contains(err.Error(), "cannot read the project repository") {
		t.Fatalf("an unreadable repository must be an error that says so, got %v", err)
	}
}

// A bundle that cannot be made is not "nothing committed": the engineer's commit exists and is NOT in the repository.
func TestABundleThatFailsIsNotNothingCommitted(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	w := workdir(t)
	if _, err := s.Prepare(ctx, "demo", "DEMO-6", w, false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(w, "notes.txt"), []byte("work\n"), 0o644)
	git(t, w, "commit", "-qam", "engineer: change")
	blob := git(t, w, "rev-parse", "HEAD:notes.txt")
	// an object of the new work is gone (the status of the tree still reads); the branch still names it. What the repository has already is not read again.
	if err := os.Remove(filepath.Join(w, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	err := s.TakeBack(ctx, "demo", "DEMO-6", w)
	if err == nil || !strings.Contains(err.Error(), "cannot bundle") {
		t.Fatalf("a failed bundle must be an error that says so, got %v", err)
	}
}

// A rejected fetch into the repository is an error as well (the engineer rewrote what an earlier round already delivered).
func TestARejectedFetchIsAnError(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	w := workdir(t)
	if _, err := s.Prepare(ctx, "demo", "DEMO-7", w, false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(w, "notes.txt"), []byte("one\n"), 0o644)
	git(t, w, "commit", "-qam", "first")
	if err := s.TakeBack(ctx, "demo", "DEMO-7", w); err != nil {
		t.Fatal(err)
	}
	git(t, w, "commit", "-q", "--amend", "-m", "rewritten") // not a fast-forward of what the repository holds
	if err := s.TakeBack(ctx, "demo", "DEMO-7", w); err == nil {
		t.Fatal("a rewritten branch was taken back without a word")
	}
}

// N1 (slice-5 recheck): the take-back used to ship what was committed on the card's branch and say nothing about the rest, so a run that left its work uncommitted, or committed it on another
// branch, ended "ok", the next agent never saw that work and the sweep later wiped it. Work that is in the agent's copy and not on the card's branch is a take-back that is not done: an error
// that says what was left and where (the engine blocks the card with it).
func TestWorkThatIsNotOnTheCardBranchIsNotAnOkTakeBack(t *testing.T) {
	cases := []struct {
		name  string
		leave func(t *testing.T, w string)
		want  []string
	}{
		{"a tracked file changed and not committed", func(t *testing.T, w string) {
			os.WriteFile(filepath.Join(w, "notes.txt"), []byte("changed, not committed\n"), 0o644)
		}, []string{"uncommitted", "notes.txt"}},
		{"a new file never added", func(t *testing.T, w string) {
			os.WriteFile(filepath.Join(w, "brand-new.txt"), []byte("new\n"), 0o644)
		}, []string{"uncommitted", "brand-new.txt"}},
		{"a commit on another branch", func(t *testing.T, w string) {
			git(t, w, "checkout", "-q", "-b", "my-own")
			os.WriteFile(filepath.Join(w, "notes.txt"), []byte("on my own branch\n"), 0o644)
			git(t, w, "commit", "-qam", "off the card")
		}, []string{"not on card/DEMO-7", "my-own"}},
		{"a commit on a detached head", func(t *testing.T, w string) {
			git(t, w, "checkout", "-q", "--detach")
			os.WriteFile(filepath.Join(w, "notes.txt"), []byte("detached\n"), 0o644)
			git(t, w, "commit", "-qam", "off the card")
		}, []string{"not on card/DEMO-7"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := store(t)
			ctx := context.Background()
			seedProject(t, s)
			w := workdir(t)
			if _, err := s.Prepare(ctx, "demo", "DEMO-7", w, false); err != nil {
				t.Fatal(err)
			}
			c.leave(t, w)
			err := s.TakeBack(ctx, "demo", "DEMO-7", w)
			if err == nil {
				t.Fatal("work left outside the card's branch ended as a take-back that went well")
			}
			for _, want := range c.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error must say %q, got %v", want, err)
				}
			}
		})
	}
	t.Run("the control: everything committed on the card's branch, nothing else around", func(t *testing.T) {
		s := store(t)
		ctx := context.Background()
		seedProject(t, s)
		w := workdir(t)
		if _, err := s.Prepare(ctx, "demo", "DEMO-7", w, false); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(w, "notes.txt"), []byte("committed\n"), 0o644)
		git(t, w, "commit", "-qam", "engineer")
		if err := s.TakeBack(ctx, "demo", "DEMO-7", w); err != nil {
			t.Fatalf("clean work on the card's branch must go back: %v", err)
		}
		if err := s.TakeBack(ctx, "demo", "DEMO-7", w); err != nil { // a run that changed nothing is not an error either
			t.Fatal(err)
		}
	})
	t.Run("the error names the agent as its cause", workTheAgentLeftIsTheAgentsFault)
}

// N2: a /work that is not a readable repository was read as "nothing committed" (success).
func TestAWorkThatIsNotARepositoryIsAnErrorNotNothingCommitted(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	w := workdir(t)
	if _, err := s.Prepare(ctx, "demo", "DEMO-8", w, false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(w, ".git", "HEAD"), []byte("garbage\n"), 0o644) // git no longer takes this for a repository
	err := s.TakeBack(ctx, "demo", "DEMO-8", w)
	if err == nil || !strings.Contains(err.Error(), "not a readable git repository") {
		t.Fatalf("an unreadable /work must be an error that says so, got %v", err)
	}
	w2 := workdir(t) // never prepared: no repository at all
	if err := s.TakeBack(ctx, "demo", "DEMO-8", w2); err == nil || !strings.Contains(err.Error(), "not a readable git repository") {
		t.Fatalf("an empty /work must be an error that says so, got %v", err)
	}
}

// N4: on timeout only bash was killed, so a child of the script (the helper, a fetch) could finish after the caller was told "not in time".
func TestATimeoutKillsTheWholeProcessGroupOfTheScript(t *testing.T) {
	dir := t.TempDir()
	mark := filepath.Join(dir, "child-finished")
	script := filepath.Join(dir, "slow.sh")
	os.WriteFile(script, []byte("#!/usr/bin/env bash\n(sleep 1; touch "+mark+") &\nwait\n"), 0o755)
	s := &Store{Script: script, Dir: dir, Image: "x"}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, _, err := s.run(ctx, "takeback"); err == nil {
		t.Fatal("a cancelled script is an error")
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a child of the script finished its work after the call had ended")
	}
}

// The product's own record of the changed files: the card's branch against main, read from the bare repository. No branch yet, or nothing committed: no change, said as "".
func TestDiffIsWhatTheCardBranchChangesAgainstMain(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	if d, err := s.Diff(ctx, "demo", "DEMO-7"); err != nil || d != "" {
		t.Fatalf("a card with no branch changed no file: %q %v", d, err)
	}
	eng := workdir(t)
	if _, err := s.Prepare(ctx, "demo", "DEMO-7", eng, false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(eng, "notes.txt"), []byte("first line\nthe change\n"), 0o644)
	git(t, eng, "commit", "-qam", "engineer: change")
	if err := s.TakeBack(ctx, "demo", "DEMO-7", eng); err != nil {
		t.Fatal(err)
	}
	d, err := s.Diff(ctx, "demo", "DEMO-7")
	if err != nil || !strings.Contains(d, "+++ b/notes.txt") || !strings.Contains(d, "+the change") {
		t.Fatalf("the diff does not show the committed change: %q %v", d, err)
	}
	if _, ok := s.Repo("nothing"); ok {
		t.Fatal("test setup")
	}
	if d, err := s.Diff(ctx, "nothing", "DEMO-7"); err != nil || d != "" {
		t.Fatalf("a project with no repository has no record: %q %v", d, err)
	}
}

// Run as a subtest of TestTheReviewerReadsWhatTheEngineerCommittedInItsOwnCopy (a new box-only test is a reviewed change: ci/gates/offbox-box-tests.sh).
// Real run 3 (R-12, R-13): after Publish the tester's Live check had to read the merged main from its run, and could not: the clone's origin is a path that does not exist in the run and the .git
// is read-only. The product has main (pull makes it the code host's before every wake); prepare puts it in the clone as origin/main, so the run reads the merged main with git show and no network.
func preparedCloneHoldsTheMainTheHostHasNow(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	w := workdir(t)
	if _, err := s.Prepare(ctx, "demo", "DEMO-8", w, false); err != nil {
		t.Fatal(err)
	}
	repo, _ := s.Repo("demo")
	// the merge on the code host: main moves, and `pull` (before the next wake) fetches it into the bare repository; played here by writing main directly
	tree := git(t, repo, "rev-parse", "main^{tree}")
	merged := git(t, repo, "commit-tree", tree, "-p", "main", "-m", "merged on the host")
	git(t, repo, "update-ref", "refs/heads/main", merged)
	if _, err := s.Prepare(ctx, "demo", "DEMO-8", w, false); err != nil {
		t.Fatal(err)
	}
	if got := git(t, w, "rev-parse", "refs/remotes/origin/main"); got != merged {
		t.Fatalf("origin/main in the prepared clone is %s, the project's main is %s", got, merged)
	}
	if got := git(t, w, "show", "origin/main:notes.txt"); !strings.Contains(got, "first line") {
		t.Fatalf("the run cannot read a file of the merged main: %q", got)
	}
}

// Run as a subtest of TestWorkThatIsNotOnTheCardBranchIsNotAnOkTakeBack.
// Real run 3 (R-5, problem 10): work the agent left outside the card's branch is the agent's doing, and the error says so in a type the engine reads, not only in words.
func workTheAgentLeftIsTheAgentsFault(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	w := workdir(t)
	if _, err := s.Prepare(ctx, "demo", "DEMO-9", w, false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(w, "notes.txt"), []byte("not committed\n"), 0o644)
	err := s.TakeBack(ctx, "demo", "DEMO-9", w)
	var af interface{ AgentFault() bool }
	if err == nil || !errors.As(err, &af) || !af.AgentFault() {
		t.Fatalf("uncommitted work must be an error that names the agent as its cause: %v", err)
	}
	if !strings.Contains(err.Error(), "uncommitted changes in: notes.txt") || strings.Contains(err.Error(), "exit status") {
		t.Errorf("the error is the agent's words, not a script's exit code: %v", err)
	}
}

// Run as a subtest of TestTheReviewerReadsWhatTheEngineerCommittedInItsOwnCopy. `ao git init SLUG` without --from makes a repository with no main (a documented form); prepare must not fail on
// it (the fetch of main exited 5), and the clone simply has no origin/main.
func aRepositoryWithNoMainIsPreparedAllTheSame(t *testing.T) {
	s := store(t)
	if err := s.Init(context.Background(), "empty", ""); err != nil {
		t.Fatal(err)
	}
	w := workdir(t)
	if _, err := s.Prepare(context.Background(), "empty", "EMPTY-1", w, false); err != nil {
		t.Fatalf("a repository with no main must be prepared: %v", err)
	}
	if b := git(t, w, "symbolic-ref", "--short", "HEAD"); b != "card/EMPTY-1" { // no commit yet: HEAD is unborn
		t.Fatalf("the clone is on %q, want the card's branch", b)
	}
}

// Slice 5 (DO knowledge): a run with no card (a chat, a check) gets a read-only look at the project's files in /work: at the commit it is told, or at main, never on a card's branch, never taken back.
func TestACardlessRunSeesTheProjectAtTheRevisionItIsGivenAndNothingIsTakenBack(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	repo, _ := s.Repo("demo")
	first := git(t, repo, "rev-parse", "main")
	second := commitOn(t, repo, "main", "later.txt")
	work := workdir(t)

	if err := s.Snapshot(ctx, "demo", first, work); err != nil {
		t.Fatal(err)
	}
	if got := git(t, work, "rev-parse", "HEAD"); got != first {
		t.Fatalf("the tree is at %s, want the revision %s", got, first)
	}
	if _, err := os.Stat(filepath.Join(work, "later.txt")); err == nil {
		t.Fatal("a file of a later commit is in the tree")
	}
	if b := git(t, work, "branch", "--show-current"); b != "" {
		t.Fatalf("the tree is on the branch %q, want a detached head", b)
	}

	os.WriteFile(filepath.Join(work, "notes.txt"), []byte("an agent wrote here\n"), 0o644) // what a run in rw mode could leave
	os.WriteFile(filepath.Join(work, "scratch.txt"), []byte("x\n"), 0o644)
	os.WriteFile(filepath.Join(work, ".git", "marker"), []byte("x"), 0o644)
	if err := s.Snapshot(ctx, "demo", second, work); err != nil {
		t.Fatal(err)
	}
	if got := git(t, work, "rev-parse", "HEAD"); got != second {
		t.Fatalf("the tree did not move to the new revision: %s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "notes.txt")); string(b) != "first line\n" {
		t.Fatalf("what the agent wrote stayed: %q", b)
	}
	if _, err := os.Stat(filepath.Join(work, "scratch.txt")); err == nil {
		t.Fatal("a file the agent made stayed in the tree")
	}
	if _, err := os.Stat(filepath.Join(work, ".git", "marker")); err != nil {
		t.Fatal("the clone was made again: a run that changes nothing must only move the tree")
	}

	if err := s.Snapshot(ctx, "demo", "", work); err != nil || git(t, work, "rev-parse", "HEAD") != second {
		t.Fatalf("with no revision the tree is at main: %v", err)
	}
	err := s.Snapshot(ctx, "demo", strings.Repeat("a", 40), work)
	if err == nil || !strings.Contains(err.Error(), "does not hold the running version") {
		t.Fatalf("a revision the repository does not hold must say so, got %v", err)
	}
	if err := s.Snapshot(ctx, "demo", "main; rm -rf /", work); err == nil {
		t.Fatal("a revision that is not a commit id was accepted")
	}
	if br := git(t, repo, "branch", "--format=%(refname:short)"); br != "main" {
		t.Fatalf("the repository has branches %q: a card-less run leaves no branch behind", br)
	}
}

// The code host is asked only when it can change the answer: never for a revision the box already holds, every time for main (which moves). A project with no repository leaves /work as it was.
func TestASnapshotGoesToTheCodeHostOnlyWhenTheRevisionIsNotHeld(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	repo, _ := s.Repo("demo")
	rev := git(t, repo, "rev-parse", "main")
	asked := 0
	s.Remote = func(context.Context, string) (Remote, bool, error) { asked++; return Remote{}, false, nil }
	work := workdir(t)
	for i := 0; i < 3; i++ {
		if err := s.Snapshot(ctx, "demo", rev, work); err != nil {
			t.Fatal(err)
		}
	}
	if asked != 0 {
		t.Fatalf("the code host was asked %d times for a revision the box holds", asked)
	}
	if err := s.Snapshot(ctx, "demo", "", work); err != nil || asked != 1 {
		t.Fatalf("main moves, so the host is asked once per run: asked %d, %v", asked, err)
	}
	if err := s.Snapshot(ctx, "demo", strings.Repeat("b", 40), work); err == nil || asked != 2 {
		t.Fatalf("an unknown revision is looked for on the host first (asked %d) and then refused: %v", asked, err)
	}
	empty := workdir(t)
	if err := s.Snapshot(ctx, "nothing", rev, empty); err != nil {
		t.Fatalf("a project with no repository is no error: %v", err)
	}
	if ents, _ := os.ReadDir(empty); len(ents) != 0 {
		t.Fatal("a project with no repository got files")
	}
}

// A revision the repository does not hold is a *NoSourceError and leaves /work empty, so the run that goes on without source sees no older tree; a code host that cannot be asked for it
// is the same, with the host's failure named.
func TestARevisionTheRepositoryLacksIsNoSourceAndLeavesWorkEmpty(t *testing.T) {
	s := store(t)
	ctx := context.Background()
	seedProject(t, s)
	work := workdir(t)
	if err := s.Snapshot(ctx, "demo", "", work); err != nil {
		t.Fatal(err)
	}
	missing := strings.Repeat("a", 40)
	var ns *NoSourceError
	if err := s.Snapshot(ctx, "demo", missing, work); !errors.As(err, &ns) || ns.Why != "" || !strings.Contains(err.Error(), "demo") || !strings.Contains(err.Error(), "aaaaaaaaaaaa") {
		t.Fatalf("want a NoSourceError naming the project and the revision, got %v", err)
	}
	if ents, _ := os.ReadDir(work); len(ents) != 0 {
		t.Fatalf("an older tree stayed in /work: %v", ents)
	}
	if err := s.Snapshot(ctx, "demo", "", work); err != nil {
		t.Fatalf("the emptied /work must be filled again: %v", err)
	}
	s.Remote = func(context.Context, string) (Remote, bool, error) {
		return Remote{URL: "http://127.0.0.1:1/x.git", Token: "t0ken"}, true, nil
	}
	ns = nil
	if err := s.Snapshot(ctx, "demo", missing, work); !errors.As(err, &ns) || ns.Why == "" || !strings.Contains(err.Error(), "code host") {
		t.Fatalf("want a NoSourceError naming the failed pull, got %v", err)
	}
	if ents, _ := os.ReadDir(work); len(ents) != 0 {
		t.Fatalf("an older tree stayed in /work after the failed pull: %v", ents)
	}
}
