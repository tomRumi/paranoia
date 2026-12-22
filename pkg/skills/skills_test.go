package skills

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

func store(t *testing.T) *Store {
	d := t.TempDir()
	script, _ := filepath.Abs("../../ops/skills/skills.sh")
	return &Store{Script: script, Repo: filepath.Join(d, "skills.git"), Export: filepath.Join(d, "export"), Image: os.Getenv("AO_TEST_GIT_IMAGE")}
}

func src(t *testing.T, files map[string]string) string {
	d := t.TempDir()
	for p, c := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(d, p)), 0o755)
		os.WriteFile(filepath.Join(d, p), []byte(c), 0o644)
	}
	return d
}

// Seeding is a commit only when the skills differ; a run's /skills is the export of main's head, one directory per commit, complete or absent; a skill's one line is read from its front matter.
func TestSeedExportAndDescribe(t *testing.T) {
	s, ctx := store(t), context.Background()
	shared := src(t, map[string]string{"alpha/SKILL.md": "---\nname: alpha\ndescription: \"Does the alpha thing\"\n---\nbody\n", "alpha/refs/x.md": "x", "notaskill/readme.md": "no SKILL.md here"})
	proj := src(t, map[string]string{"beta/SKILL.md": "---\nname: beta\ndescription: Beta for one project\n---\n"})
	c1, err := s.Seed(ctx, shared, proj)
	if err != nil || len(c1) != 40 {
		t.Fatalf("seed: %q %v", c1, err)
	}
	if c2, _ := s.Seed(ctx, shared, proj); c2 != c1 {
		t.Errorf("seeding the same skills made a commit: %s -> %s", c1, c2)
	}
	dir, commit, err := s.Mount(ctx)
	if err != nil || commit != c1 || filepath.Base(dir) != c1 {
		t.Fatalf("mount: %s %s %v", dir, commit, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "alpha", "refs", "x.md")); err != nil {
		t.Errorf("the export lacks a file of the skill: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "notaskill")); err == nil {
		t.Errorf("a folder without SKILL.md was seeded")
	}
	path, desc, err := Describe(dir, "alpha")
	if err != nil || path != "/skills/alpha/SKILL.md" || desc != "Does the alpha thing" {
		t.Errorf("describe: %q %q %v", path, desc, err)
	}
	if _, _, err := Describe(dir, "ghost"); err == nil || !strings.Contains(err.Error(), "not in the skills repository") {
		t.Errorf("a missing skill must be said in words: %v", err)
	}
	if _, _, err := Describe(dir, "../etc"); err == nil {
		t.Errorf("a path-like name was accepted")
	}
	// a change makes a new commit and a new export; the old export stays (a running run keeps the commit it started with)
	proj2 := src(t, map[string]string{"beta/SKILL.md": "---\nname: beta\ndescription: Beta, changed\n---\n"})
	c3, _ := s.Seed(ctx, shared, proj2)
	d3, cm3, _ := s.Mount(ctx)
	if c3 == c1 || cm3 != c3 || d3 == dir {
		t.Errorf("a changed skill must be a new commit and a new directory: %s %s", c1, c3)
	}
	if _, err := os.Stat(filepath.Join(dir, "beta", "SKILL.md")); err != nil {
		t.Errorf("the export of the earlier commit was changed or removed")
	}
	// the export is read-only data: nothing in it is writable by the others, and the repository holds the history
	if out, _ := exec.Command("git", "--git-dir", s.Repo, "log", "--format=%s").Output(); strings.Count(string(out), "seed:") != 2 {
		t.Errorf("history: %s", out)
	}
}

// podmanWith puts a podman on PATH whose `image exists` answers yes or no (a test of the clone that needs no container); anything else is a call the test must not reach.
func podmanWith(t *testing.T, exists bool) {
	t.Helper()
	dir, rc := t.TempDir(), "1"
	if exists {
		rc = "0"
	}
	os.WriteFile(filepath.Join(dir, "podman"), []byte("#!/bin/sh\n[ \"$1 $2\" = \"image exists\" ] && exit "+rc+"\necho \"unexpected podman call: $*\" >&2\nexit 99\n"), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A run with skill_write gets a clone on its own branch; asking again leaves what is there alone (it may hold what the agent wrote).
func TestCloneIsMadeOnceOnItsOwnBranch(t *testing.T) {
	podmanWith(t, true)
	s, ctx := store(t), context.Background()
	s.Image = "localhost/ao-tools-build:1"
	s.Seed(ctx, src(t, map[string]string{"alpha/SKILL.md": "---\ndescription: a\n---\n"}))
	d := filepath.Join(t.TempDir(), "skills-new")
	if err := s.Clone(ctx, d, "skill/CHK-1/engineer"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(d, "alpha", "SKILL.md"), []byte("agent edit"), 0o644)
	if err := s.Clone(ctx, d, "skill/CHK-1/engineer"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "alpha", "SKILL.md")); string(b) != "agent edit" {
		t.Errorf("a second clone request overwrote the agent's work: %q", b)
	}
	if out, _ := exec.Command("git", "-C", d, "rev-parse", "--abbrev-ref", "HEAD").Output(); strings.TrimSpace(string(out)) != "skill/CHK-1/engineer" {
		t.Errorf("branch %q", out)
	}
}

// The review of PR #48: the skills take-back runs in the git helper's image too, and nothing checked that it is there. A run with skill_write is not given a clone it could not hand
// back: the clone is refused with the image named (a configuration finding the launcher turns into a Block that links to the Health page), and so is a take-back.
func TestACloneAndATakebackWithoutTheImageSayWhichImage(t *testing.T) {
	podmanWith(t, false)
	s, ctx := store(t), context.Background()
	s.Image = "localhost/ao-tools-build:1"
	s.Seed(ctx, src(t, map[string]string{"alpha/SKILL.md": "---\ndescription: a\n---\n"}))
	d := filepath.Join(t.TempDir(), "skills-new")
	for what, err := range map[string]error{"clone": s.Clone(ctx, d, "skill/CHK-3/engineer"), "takeback": func() error { _, err := s.Takeback(ctx, d); return err }()} {
		var mi interface{ MissingImage() string }
		if !errors.As(err, &mi) || mi.MissingImage() != "localhost/ao-tools-build:1" {
			t.Fatalf("%s without the image must say which image is missing, got %v", what, err)
		}
	}
	if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
		t.Fatal("no clone is made that could not be handed back")
	}
}

// The take-back reads the agent's branch in a container with no network: what comes back is a branch skill/..., main is not touched. Needs a container image with git (AO_TEST_GIT_IMAGE).
func TestTakebackBringsTheBranchBackAndNeverMain(t *testing.T) {
	if os.Getenv("AO_TEST_GIT_IMAGE") == "" {
		if os.Getenv("AO_REQUIRE_GIT_IMAGE") == "1" {
			t.Fatal("AO_TEST_GIT_IMAGE is not set: the take-back is not tested")
		}
		t.Skip("no git image")
	}
	s, ctx := store(t), context.Background()
	s.Seed(ctx, src(t, map[string]string{"alpha/SKILL.md": "---\ndescription: a\n---\n"}))
	main0, _ := s.run(ctx, "head", s.Repo)
	d := filepath.Join(t.TempDir(), "skills-new")
	if err := s.Clone(ctx, d, "skill/CHK-2/engineer"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(d, "alpha", "NEW.md"), []byte("learned"), 0o644)
	for _, a := range [][]string{{"add", "-A"}, {"-c", "user.name=agent", "-c", "user.email=a@b", "commit", "-m", "agent change"}} {
		if out, err := exec.Command("git", append([]string{"-C", d}, a...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	os.Chmod(d, 0o755)
	b, err := s.Takeback(ctx, d)
	if err != nil || b != "skill/CHK-2/engineer" {
		t.Fatalf("takeback: %q %v", b, err)
	}
	if out, _ := exec.Command("git", "--git-dir", s.Repo, "show", "skill/CHK-2/engineer:alpha/NEW.md").Output(); string(out) != "learned" {
		t.Errorf("the branch lacks the agent's file: %q", out)
	}
	if main1, _ := s.run(ctx, "head", s.Repo); main1 != main0 {
		t.Errorf("main moved: %s -> %s", main0, main1)
	}
}

// The same class as the git take-back (slice-5 recheck N4): on timeout the script's children must go with it.
func TestATimeoutKillsTheWholeProcessGroupOfTheScript(t *testing.T) {
	dir := t.TempDir()
	mark := filepath.Join(dir, "child-finished")
	script := filepath.Join(dir, "slow.sh")
	os.WriteFile(script, []byte("#!/usr/bin/env bash\n(sleep 1; touch "+mark+") &\nwait\n"), 0o755)
	s := &Store{Script: script, Repo: dir, Export: dir}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := s.run(ctx, "head"); err == nil {
		t.Fatal("a cancelled script is an error")
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a child of the script finished its work after the call had ended")
	}
}

// A restore (R23 known risk) clones the skills repository at the exported commit into a box that has none: main is that commit, the other branches come along, a second restore of the
// same commit changes nothing, and a box that already holds skills, a commit the repository lacks and an address that cannot be cloned are refused in words.
func TestRestoreClonesTheRepositoryAtTheCommit(t *testing.T) {
	origin, ctx := store(t), context.Background()
	c1, err := origin.Seed(ctx, src(t, map[string]string{"alpha/SKILL.md": "---\ndescription: a\n---\n"}))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "--git-dir", origin.Repo, "branch", "skill/CHK-3/engineer", c1).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	c2, _ := origin.Seed(ctx, src(t, map[string]string{"alpha/SKILL.md": "---\ndescription: a, later\n---\n"}))
	url := "file://" + origin.Repo
	s := store(t)
	if err := s.Restore(ctx, url, c1); err != nil {
		t.Fatal(err)
	}
	if h, _ := s.Head(ctx); h != c1 {
		t.Errorf("main after the restore is %s, not the exported commit %s (the origin's main is %s)", h, c1, c2)
	}
	if out, err := exec.Command("git", "--git-dir", s.Repo, "rev-parse", "skill/CHK-3/engineer").Output(); err != nil || strings.TrimSpace(string(out)) != c1 {
		t.Errorf("the agent's branch did not come with the restore: %q %v", out, err)
	}
	if dir, commit, err := s.Mount(ctx); err != nil || commit != c1 {
		t.Errorf("the restored repository does not mount: %s %s %v", dir, commit, err)
	} else if b, _ := os.ReadFile(filepath.Join(dir, "alpha", "SKILL.md")); !strings.Contains(string(b), "description: a\n") {
		t.Errorf("the mounted skill is not the one of the commit: %q", b)
	}
	if err := s.Restore(ctx, url, c1); err != nil {
		t.Errorf("a second restore of the same commit: %v", err)
	}
	if err := s.Restore(ctx, url, c2); err == nil || !strings.Contains(err.Error(), "already holds") {
		t.Errorf("a restore over skills that are there must be refused in words: %v", err)
	}
	for _, c := range []struct{ url, commit, words string }{
		{url, strings.Repeat("0", 40), "does not hold the commit"},
		{"file://" + filepath.Join(t.TempDir(), "none.git"), c1, "could not be cloned"},
		{url, "main", "not a commit"},
	} {
		n := store(t)
		if err := n.Restore(ctx, c.url, c.commit); err == nil || !strings.Contains(err.Error(), c.words) {
			t.Errorf("restore %s at %s: want %q, got %v", c.url, c.commit, c.words, err)
		}
		if _, err := os.Stat(n.Repo); err == nil {
			t.Errorf("a refused restore left %s behind", n.Repo)
		}
	}
}

// The Skills page's save (R46 item 2): a skill's SKILL.md edited in the GUI is a new commit on main by the person who saved it; the next export holds it, the old commit's export is
// unchanged (a run keeps its own), the log lists both, and a save that changes nothing is refused.
func TestASaveIsANewCommitOnMainByItsAuthor(t *testing.T) {
	s, ctx := store(t), context.Background()
	c1, err := s.Seed(ctx, src(t, map[string]string{"alpha/SKILL.md": "---\nname: alpha\ndescription: one\n---\nold body\n"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Mount(ctx); err != nil { // the export a run of c1 mounts
		t.Fatal(err)
	}
	c2, err := s.Save(ctx, "alpha", "---\nname: alpha\ndescription: two\n---\nnew body\n", "boss")
	if err != nil || len(c2) != 40 || c2 == c1 {
		t.Fatalf("save: %q %v", c2, err)
	}
	dir, head, err := s.Mount(ctx)
	if err != nil || head != c2 {
		t.Fatalf("main is at the save: %s %v", head, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "alpha", "SKILL.md")); !strings.Contains(string(b), "new body") {
		t.Errorf("the export of the new head holds the saved text: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(s.Export, c1, "alpha", "SKILL.md")); !strings.Contains(string(b), "old body") {
		t.Errorf("the export of the old commit is unchanged: %q", b)
	}
	vs, err := s.Versions(ctx, "alpha")
	if err != nil || len(vs) != 2 || vs[0].Commit != c2 || vs[0].Who != "boss" || vs[1].Commit != c1 {
		t.Fatalf("versions newest first, the save by boss: %+v %v", vs, err)
	}
	if got := List(dir); len(got) != 1 || got[0] != "alpha" {
		t.Errorf("List: %v", got)
	}
	if _, err := s.Save(ctx, "alpha", "---\nname: alpha\ndescription: two\n---\nnew body\n", "boss"); err == nil || !strings.Contains(err.Error(), "nothing changed") {
		t.Errorf("a save with the same text is refused: %v", err)
	}
	if _, err := s.Save(ctx, "../x", "y", "boss"); err == nil {
		t.Error("a name that is not a skill's is refused")
	}
}
