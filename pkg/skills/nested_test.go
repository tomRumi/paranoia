package skills

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// bareRepo commits files to a new repository and serves it as root/name.git: a remote laid out as its owner keeps it, not as Seed writes one.
func bareRepo(t *testing.T, root, name string, files map[string]string) {
	t.Helper()
	work := src(t, files)
	for _, a := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "skills"}} {
		if out, err := exec.Command("git", append([]string{"-C", work}, a...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", a, err, out)
		}
	}
	os.RemoveAll(filepath.Join(root, name+".git"))
	if out, err := exec.Command("git", "clone", "-q", "--bare", work, filepath.Join(root, name+".git")).CombinedOutput(); err != nil {
		t.Fatalf("bare: %v %s", err, out)
	}
}

// The owner's library keeps its skills in folders by category (skills/<category>/<name>/SKILL.md, and some at skills/<name>/): a source of it listed 0 skills on
// production (2026-11-23). Each skill is listed and mounted by its own folder's name; a SKILL.md inside a skill is part of that skill; two skills with one name are refused in words.
func TestASourceSortedInFoldersListsEachSkillByName(t *testing.T) {
	ctx, remotes := context.Background(), t.TempDir()
	bareRepo(t, remotes, "lib", map[string]string{
		"README.md":                            "the library",
		"skills/browse/SKILL.md":               "---\ndescription: Browse\n---\n",
		"skills/dev/review/SKILL.md":           "---\ndescription: Review a change\n---\nbody\n",
		"skills/dev/review/refs/x.md":          "x",
		"skills/dev/review/sub/inner/SKILL.md": "---\ndescription: part of review\n---\n",
		"skills/ops/plan/SKILL.md":             "---\ndescription: Plan the work\n---\n",
	})
	url := gitServer(t, remotes, "").URL + "/lib.git"
	s := store(t)
	c1, err := s.Mirror(ctx, "lib", url, "main", "")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := s.ExportAt(ctx, "lib", c1)
	if err != nil {
		t.Fatal(err)
	}
	if l := ListPlain(dir); strings.Join(l, ",") != "browse,plan,review" {
		t.Fatalf("the skills of a library sorted in folders: %v", l)
	}
	if d, err := DescribePlain(dir, "review"); err != nil || d != "Review a change" {
		t.Fatalf("describe: %q %v", d, err)
	}
	for _, p := range []string{"review/refs/x.md", "review/sub/inner/SKILL.md"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Errorf("the skill lost a file of its own (%s): %v", p, err)
		}
	}
	// a name the remote chose is data: one with a line break must not reach outside the export (Fable, PR #80: "Z\n../othersource" moved a sibling export in)
	outside := filepath.Join(s.MirrorExport("lib"), "othersource")
	os.MkdirAll(outside, 0o755)
	os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte("---\ndescription: another export\n---\n"), 0o644)
	bareRepo(t, remotes, "lib", map[string]string{"Z\n../othersource/SKILL.md": "---\ndescription: x\n---\n", "skills/ok/SKILL.md": "---\ndescription: ok\n---\n"})
	c3, err := s.Mirror(ctx, "lib", url, "main", "")
	if err != nil {
		t.Fatal(err)
	}
	d3, err := s.ExportAt(ctx, "lib", c3)
	if _, serr := os.Stat(filepath.Join(outside, "SKILL.md")); serr != nil {
		t.Fatalf("an export moved a folder from outside itself: %v (export %v)", serr, err)
	}
	if err != nil || strings.Join(ListPlain(d3), ",") != "ok" {
		t.Fatalf("a strange name must be left where it is and the rest listed: %v %v", ListPlain(d3), err)
	}
	bareRepo(t, remotes, "lib", map[string]string{"skills/dev/plan/SKILL.md": "---\ndescription: a\n---\n", "skills/ops/plan/SKILL.md": "---\ndescription: b\n---\n"})
	c2, err := s.Mirror(ctx, "lib", url, "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExportAt(ctx, "lib", c2); err == nil || !strings.Contains(err.Error(), "two skills are named plan") {
		t.Fatalf("two skills with one name: %v", err)
	}
}
