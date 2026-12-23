package skills

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func md(d string) string { return "---\ndescription: " + d + "\n---\n" }

// A deploy seeds the product's skills (`ao skills seed`): it must keep what this box added, edited or removed, and go on updating, and removing, what nobody touched.
func TestSeedingKeepsWhatThisBoxMadeOfASkill(t *testing.T) {
	s, ctx := store(t), context.Background()
	v1 := src(t, map[string]string{"kept/SKILL.md": md("v1"), "kept/old.md": "x", "edited/SKILL.md": md("v1"), "removed/SKILL.md": md("v1"), "dropped/SKILL.md": md("v1"), "kept-on/SKILL.md": md("v1")})
	if _, err := s.Seed(ctx, v1); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"made", "edited", "kept-on"} {
		if _, err := s.Save(ctx, n, md("mine"), "owner"); err != nil {
			t.Fatal(err)
		}
	}
	// the owner removes a skill by hand, in a commit of their own
	w := filepath.Join(t.TempDir(), "w")
	for _, a := range [][]string{{"clone", "-q", s.Repo, w}, {"-C", w, "rm", "-rq", "removed"}, {"-C", w, "-c", "user.name=owner", "-c", "user.email=o@o", "commit", "-qm", "gone"}, {"-C", w, "push", "-q", "origin", "main"}} {
		if out, err := exec.Command("git", a...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
	v2 := src(t, map[string]string{"kept/SKILL.md": md("v2"), "edited/SKILL.md": md("v2"), "removed/SKILL.md": md("v2"), "new/SKILL.md": md("v2")})
	head, err := s.Seed(ctx, v2)
	if err != nil {
		t.Fatal(err)
	}
	dir, _, err := s.Mount(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if l := strings.Join(List(dir), ","); l != "edited,kept,kept-on,made,new" {
		t.Fatalf("after the seed: %s", l)
	}
	for n, want := range map[string]string{"kept": "v2", "edited": "mine", "made": "mine", "new": "v2"} {
		if _, d, err := Describe(dir, n); err != nil || d != want {
			t.Errorf("%s: %q %v, want %q", n, d, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "kept", "old.md")); err == nil {
		t.Errorf("a file the product dropped from its own skill is still there")
	}
	if again, err := s.Seed(ctx, v2); err != nil || again != head {
		t.Errorf("seeding again made a commit: %s -> %s %v", head, again, err)
	}
}

// Seed directories with no skill at all are a broken checkout, not a product without skills: nothing is removed.
func TestSeedingFromNothingRemovesNothing(t *testing.T) {
	s, ctx := store(t), context.Background()
	head, err := s.Seed(ctx, src(t, map[string]string{"a/SKILL.md": md("v1")}))
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.Seed(ctx, t.TempDir()); err != nil || again != head {
		t.Errorf("an empty seed directory: %s -> %s %v", head, again, err)
	}
}

// A save made while a deploy seeds is not lost: the seed moves main only from the head it read, and starts again when main moved.
func TestASaveDuringASeedIsNotLost(t *testing.T) {
	s, ctx := store(t), context.Background()
	if _, err := s.Seed(ctx, src(t, map[string]string{"a/SKILL.md": md("v1")})); err != nil {
		t.Fatal(err)
	}
	// a git that saves a skill just before the seed's first write of main
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, flag := t.TempDir(), filepath.Join(t.TempDir(), "done")
	note := filepath.Join(t.TempDir(), "SKILL.md")
	os.WriteFile(note, []byte(md("saved meanwhile")), 0o644)
	os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nif [ ! -e '"+flag+"' ]; then case \" $* \" in *' commit-tree '*' seed: '*) touch '"+flag+"'; '"+s.Script+"' save '"+s.Repo+"' meanwhile '"+note+"' owner >/dev/null;; esac; fi\nexec '"+real+"' \"$@\"\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := s.Seed(ctx, src(t, map[string]string{"a/SKILL.md": md("v2")})); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(flag); err != nil {
		t.Fatal("the save never ran: the test proves nothing")
	}
	dir, _, err := s.Mount(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if l := strings.Join(List(dir), ","); l != "a,meanwhile" {
		t.Fatalf("the save during the seed: %s", l)
	}
}

// The export lifts a skill in a folder to its own name, and refuses two skills of one name: a save (or a seed) that would make such a pair would stop every run's /skills.
func TestANameThatASkillInAFolderHasIsRefused(t *testing.T) {
	s, ctx := store(t), context.Background()
	bareRepo(t, filepath.Dir(s.Repo), "skills", map[string]string{"dev/review/SKILL.md": md("nested")})
	for _, n := range []string{"review", "dev"} {
		if _, err := s.Save(ctx, n, md("mine"), "owner"); err == nil || !strings.Contains(err.Error(), "folder") {
			t.Errorf("saving %q: %v", n, err)
		}
	}
	if _, err := s.Seed(ctx, src(t, map[string]string{"review/SKILL.md": md("seed"), "plan/SKILL.md": md("seed")})); err != nil {
		t.Fatal(err)
	}
	dir, _, err := s.Mount(ctx)
	if err != nil {
		t.Fatalf("the skills can no longer be mounted: %v", err)
	}
	if l := strings.Join(List(dir), ","); l != "plan,review" {
		t.Fatalf("skills: %s", l)
	}
	if _, d, _ := Describe(dir, "review"); d != "nested" {
		t.Errorf("the box's skill was replaced: %q", d)
	}
}
