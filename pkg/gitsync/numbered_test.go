package gitsync

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// numberedRepo is a project whose main holds migrations/0770_base.sql and, with declared, marks migrations as numbered files. commit writes files (a text "-" removes the file) on a
// branch, a card's branch starting at main.
type numberedRepo struct {
	t    *testing.T
	s    *Store
	repo string
}

func newNumbered(t *testing.T, declared bool) *numberedRepo {
	script, _ := filepath.Abs("../../ops/git/gitsync.sh")
	s := &Store{Script: script, Dir: t.TempDir()}
	seedProject(t, s)
	repo, _ := s.Repo("demo")
	r := &numberedRepo{t, s, repo}
	files := map[string]string{"migrations/0770_base.sql": "-- migration 0770\n", "docs/db.md": "The file 0771_later is not there yet; migration 0771 neither.\n"}
	if declared {
		files[".gitattributes"] = "migrations/*.sql numbered\n"
	}
	r.commit("main", files)
	return r
}

func (r *numberedRepo) worktree(branch string, do func(w string)) string {
	r.t.Helper()
	if exec := git(r.t, r.repo, "branch", "--list", branch); exec == "" {
		git(r.t, r.repo, "branch", branch, "main")
	}
	w := filepath.Join(r.t.TempDir(), "w")
	git(r.t, r.repo, "worktree", "add", "-q", "-f", w, branch)
	do(w)
	git(r.t, r.repo, "worktree", "remove", "--force", w)
	return git(r.t, r.repo, "rev-parse", branch)
}

func (r *numberedRepo) commit(branch string, files map[string]string) string {
	r.t.Helper()
	return r.worktree(branch, func(w string) {
		for name, text := range files {
			p := filepath.Join(w, name)
			if text == "-" {
				os.Remove(p)
				continue
			}
			os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
				r.t.Fatal(err)
			}
		}
		git(r.t, w, "add", "-A")
		git(r.t, w, "commit", "-qm", "work on "+branch)
	})
}

func (r *numberedRepo) update(card string) (string, [][2]string, error) {
	head, _, renamed, err := r.s.Update(context.Background(), "demo", card)
	return head, renamed, err
}

func (r *numberedRepo) show(rev, file string) string {
	r.t.Helper()
	return git(r.t, r.repo, "show", rev+":"+file)
}

func (r *numberedRepo) migrations(rev string) []string {
	return strings.Fields(git(r.t, r.repo, "ls-tree", "--name-only", rev, "migrations/"))
}

func (r *numberedRepo) publish(card string) {
	r.t.Helper()
	git(r.t, r.repo, "update-ref", "refs/heads/main", git(r.t, r.repo, "rev-parse", "card/"+card))
}

func (r *numberedRepo) unseen(head, seen string) int {
	r.t.Helper()
	list, err := r.s.Unseen(context.Background(), "demo", head, seen)
	if err != nil {
		r.t.Fatal(err)
	}
	return len(list)
}

// PAR-243 A1, A2, A3, A4: of two cards with one number the first is published, and the second's update gives its file the next number with everything that names it on the card's lines.
func TestTheSecondCardWithANumberTakesTheNextOne(t *testing.T) {
	r := newNumbered(t, true)
	r.commit("card/DEMO-1", map[string]string{"migrations/0771_first.sql": "SELECT 1;\n"})
	code := "file := \"0771_second.sql\" // 0771_second, migration 0771\nstem := \"0771_second\"\nwant(version=771)\nos.Chmod(f, 0771)\nrun(\"SELECT 771\")\nother := \"10771_second\"\r\nlast := 1"
	seen := r.commit("card/DEMO-2", map[string]string{
		"migrations/0771_second.sql": "-- Migration 0771.\n-- down: DELETE FROM ao.schema_version WHERE version=771;\nSELECT 2;\n",
		"code.go":                    code,
		"docs/db.md":                 "The file 0771_later is not there yet; migration 0771 neither.\nThe card adds 0771_second.sql (migration 0771).\n",
	})
	r.publish("DEMO-1")
	head, renamed, err := r.update("DEMO-2")
	if err != nil {
		t.Fatal(err)
	}
	if want := [][2]string{{"migrations/0771_second.sql", "migrations/0772_second.sql"}}; !slices.Equal(renamed, want) {
		t.Fatalf("renamed %q, want %q", renamed, want)
	}
	if got, want := r.migrations(head), []string{"migrations/0770_base.sql", "migrations/0771_first.sql", "migrations/0772_second.sql"}; !slices.Equal(got, want) {
		t.Fatalf("files %q", got)
	}
	for file, want := range map[string]string{
		"migrations/0772_second.sql": "-- Migration 0772.\n-- down: DELETE FROM ao.schema_version WHERE version=772;\nSELECT 2;",
		"code.go":                    strings.TrimSpace(strings.NewReplacer("0771_second.sql\"", "0772_second.sql\"", "// 0771_second, migration 0771", "// 0772_second, migration 0772", "\"0771_second\"", "\"0772_second\"", "version=771", "version=772").Replace(code)),
		"docs/db.md":                 "The file 0771_later is not there yet; migration 0771 neither.\nThe card adds 0772_second.sql (migration 0772).",
		"migrations/0770_base.sql":   "-- migration 0770",
	} {
		if got := r.show(head, file); got != want {
			t.Errorf("%s:\n%q\nwant\n%q", file, got, want)
		}
	}
	if n := r.unseen(head, seen); n != 0 {
		t.Fatalf("unseen after the renumbering: %d", n)
	}
	// a push that failed is tried again: the same head, and the renames said again
	if again, moved, err := r.update("DEMO-2"); err != nil || again != head || !slices.Equal(moved, renamed) {
		t.Fatalf("again: %q %q %v", again, moved, err)
	}
	later := r.commit("card/DEMO-2", map[string]string{"late.txt": "late\n"})
	if n := r.unseen(later, seen); n != 1 {
		t.Fatalf("a later commit: unseen %d, want 1", n)
	}
}

// PAR-243 A2: a number lower than main's highest moves up too, several files keep their order, and one that is above already stays.
func TestLowerNumbersMoveUpInTheirOrder(t *testing.T) {
	r := newNumbered(t, true)
	r.commit("card/DEMO-2", map[string]string{"migrations/0771_a.sql": "-- migration 0771, before 0772_b.sql\n", "migrations/0772_b.sql": "-- migration 0772, after 0771_a.sql\n", "migrations/0780_c.sql": "SELECT 3;\n"})
	r.commit("main", map[string]string{"migrations/0775_main.sql": "SELECT 1;\n"})
	head, renamed, err := r.update("DEMO-2")
	want := [][2]string{{"migrations/0771_a.sql", "migrations/0776_a.sql"}, {"migrations/0772_b.sql", "migrations/0777_b.sql"}}
	if err != nil || !slices.Equal(renamed, want) {
		t.Fatalf("renamed %q %v, want %q", renamed, err, want)
	}
	if a, b := r.show(head, "migrations/0776_a.sql"), r.show(head, "migrations/0777_b.sql"); a != "-- migration 0776, before 0777_b.sql" || b != "-- migration 0777, after 0776_a.sql" {
		t.Fatalf("%q %q", a, b)
	}
	if !slices.Contains(r.migrations(head), "migrations/0780_c.sql") {
		t.Fatalf("files %q", r.migrations(head))
	}
}

// PAR-243 A4: unseen accepts only the very tree the update would make: one more line, or another renumbering, is named.
func TestAMergeThatRenumbersOtherwiseIsNamed(t *testing.T) {
	r := newNumbered(t, true)
	seen := r.commit("card/DEMO-2", map[string]string{"migrations/0771_second.sql": "SELECT 2;\n"})
	r.commit("main", map[string]string{"migrations/0771_first.sql": "SELECT 1;\n"})
	for name, c := range map[string]struct {
		to, text string
		unseen   int
	}{
		"the update's own": {"0772_second.sql", "SELECT 2;\n", 0},
		"one more line":    {"0772_second.sql", "SELECT 2;\nDROP TABLE x;\n", 1},
		"another number":   {"0773_second.sql", "SELECT 2;\n", 1},
	} {
		git(t, r.repo, "update-ref", "refs/heads/card/DEMO-2", seen)
		head := r.worktree("card/DEMO-2", func(w string) {
			git(t, w, "merge", "-q", "--no-ff", "--no-commit", "main")
			os.Remove(filepath.Join(w, "migrations/0771_second.sql"))
			os.WriteFile(filepath.Join(w, "migrations", c.to), []byte(c.text), 0o644)
			git(t, w, "add", "-A")
			git(t, w, "commit", "-qm", "Merge main into card/DEMO-2")
		})
		if n := r.unseen(head, seen); n != c.unseen {
			t.Errorf("%s: unseen %d, want %d", name, n, c.unseen)
		}
	}
}

// PAR-243: where the new number cannot be given for certain, the update says why and changes nothing.
func TestAnUnclearRenumberingChangesNothing(t *testing.T) {
	second := "migrations/0771_second.sql"
	for name, c := range map[string]struct {
		files map[string]string
		why   string
	}{
		"a bare number in a document":      {map[string]string{"note.md": "See 0771 for the table.\n"}, "note.md: See 0771 for the table."},
		"a bare number in a comment":       {map[string]string{"code.go": "x() // as 0771 does\n"}, "code.go: x() // as 0771 does"},
		"a bare number in quotes":          {map[string]string{"code_test.go": "if n < \"0771\" {\n"}, "code_test.go"},
		"two files with one number":        {map[string]string{"migrations/0771_other.sql": "SELECT 3;\n"}, "two new files in migrations have the number 771"},
		"a numbered file of main removed":  {map[string]string{"migrations/0770_base.sql": "-"}, "removes or renames migrations/0770_base.sql"},
		"a name without a number":          {map[string]string{"migrations/extra.sql": "SELECT 3;\n"}, "is not a plain file named NNNN_name"},
		"an odd name":                      {map[string]string{"migrations/0771_o dd.sql": "SELECT 3;\n", second: "-"}, "is not a plain file named NNNN_name"},
		"a mode in a document is not bare": {map[string]string{"note.md": "Run chmod 0771 on it.\n"}, ""},
		"a number in code is not refused":  {map[string]string{"code.go": "os.Chmod(f, 0771)\nn := 771 + 0771\nos.WriteFile(f, b, \"0771\") // mode\n"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newNumbered(t, true)
			files := map[string]string{second: "SELECT 2;\n"}
			for f, text := range c.files {
				files[f] = text
			}
			if files[second] == "-" {
				delete(files, second)
			}
			before := r.commit("card/DEMO-2", files)
			r.commit("main", map[string]string{"migrations/0771_first.sql": "SELECT 1;\n"})
			head, _, err := r.update("DEMO-2")
			if c.why == "" {
				if err != nil || head == before {
					t.Fatalf("not updated: %v", err)
				}
				return
			}
			var u *BaseUnnumberedError
			if !errors.As(err, &u) || !strings.Contains(u.Why, c.why) {
				t.Fatalf("%v, want %q", err, c.why)
			}
			if git(t, r.repo, "rev-parse", "card/DEMO-2") != before {
				t.Fatal("the branch must stay as it was")
			}
		})
	}
}

// PAR-243 A6 and the review: with nothing to renumber, or without the mark on main, the update is the merge it always was, whatever the card does with numbered files.
func TestWithoutARenumberingTheUpdateIsGitsOwnMerge(t *testing.T) {
	for name, c := range map[string]struct {
		declared bool
		card     map[string]string
		mains    string
	}{
		"not declared":                       {false, map[string]string{"migrations/0771_second.sql": "SELECT 2;\n"}, "migrations/0771_first.sql"},
		"an old migration deleted":           {true, map[string]string{"migrations/0770_base.sql": "-"}, "other.txt"},
		"an old migration renamed":           {true, map[string]string{"migrations/0770_base.sql": "-", "migrations/0770_renamed.sql": "-- migration 0770\n"}, "migrations/0760_low.sql"},
		"a number above main's":              {true, map[string]string{"migrations/0772_second.sql": "SELECT 2;\n", "note.md": "see 0772\n"}, "migrations/0771_first.sql"},
		"the card declares it, main not yet": {false, map[string]string{".gitattributes": "migrations/*.sql numbered\n", "migrations/0771_second.sql": "SELECT 2;\n"}, "migrations/0771_first.sql"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newNumbered(t, c.declared)
			own := r.commit("card/DEMO-2", c.card)
			main := r.commit("main", map[string]string{c.mains: "SELECT 1;\n"})
			head, renamed, err := r.update("DEMO-2")
			if err != nil || len(renamed) != 0 {
				t.Fatalf("%q %v", renamed, err)
			}
			if got, want := git(t, r.repo, "rev-parse", head+"^{tree}"), git(t, r.repo, "merge-tree", "--write-tree", own, main); got != want {
				t.Fatalf("tree %s, git's own %s", got, want)
			}
		})
	}
}

// PAR-214 with PAR-243: two cards add a line to a list main merges by union and take the same number; the second's update keeps both lines, gives the next number and follows it on its own line.
func TestAnUpdateMergesAUnionListAndRenumbers(t *testing.T) {
	r := newNumbered(t, false)
	r.commit("main", map[string]string{".gitattributes": "list.txt merge=union\nmigrations/*.sql numbered\n", "list.txt": "base\n"})
	r.commit("card/DEMO-1", map[string]string{"migrations/0771_first.sql": "SELECT 1;\n", "list.txt": "base\n0771_first.sql\n"})
	seen := r.commit("card/DEMO-2", map[string]string{"migrations/0771_second.sql": "SELECT 2;\n", "list.txt": "base\n0771_second.sql\n"})
	r.publish("DEMO-1")
	head, renamed, err := r.update("DEMO-2")
	if want := [][2]string{{"migrations/0771_second.sql", "migrations/0772_second.sql"}}; err != nil || !slices.Equal(renamed, want) {
		t.Fatalf("renamed %q %v, want %q", renamed, err, want)
	}
	if got := r.show(head, "list.txt"); got != "base\n0772_second.sql\n0771_first.sql" {
		t.Fatalf("list %q", got)
	}
	if n := r.unseen(head, seen); n != 0 {
		t.Fatalf("unseen %d", n)
	}
}
