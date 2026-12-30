package gitsync

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// placesRepo is a bare repository of project demo, and a way to commit files to one of its branches.
type placesRepo struct {
	t    *testing.T
	s    *Store
	repo string
}

func newPlacesRepo(t *testing.T) *placesRepo {
	script, _ := filepath.Abs("../../ops/git/gitsync.sh")
	s := &Store{Script: script, Dir: t.TempDir()}
	seedProject(t, s)
	repo, _ := s.Repo("demo")
	return &placesRepo{t, s, repo}
}

func (r *placesRepo) on(branch string, do func(dir string)) string {
	r.t.Helper()
	w := filepath.Join(r.t.TempDir(), "w")
	if _, err := os.Stat(filepath.Join(r.repo, "refs", "heads", branch)); err != nil && branch != "main" {
		git(r.t, r.repo, "branch", "-f", branch, "main")
	}
	git(r.t, r.repo, "worktree", "add", "-q", "-f", w, branch)
	do(w)
	git(r.t, w, "add", "-A", "-f")
	git(r.t, w, "commit", "-qm", "work")
	git(r.t, r.repo, "worktree", "remove", "--force", w)
	return git(r.t, r.repo, "rev-parse", branch)
}

func (r *placesRepo) write(branch string, files map[string]string) string {
	r.t.Helper()
	return r.on(branch, func(w string) {
		for name, text := range files {
			os.MkdirAll(filepath.Dir(filepath.Join(w, name)), 0o755)
			if err := os.WriteFile(filepath.Join(w, name), []byte(text), 0o644); err != nil {
				r.t.Fatal(err)
			}
		}
	})
}

func lines(n int, changed map[int]string) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		if s, ok := changed[i]; ok {
			b.WriteString(s + "\n")
			continue
		}
		fmt.Fprintf(&b, "line %d\n", i)
	}
	return b.String()
}

func card(key string, places ...string) contract.CardPlaces {
	p, err := contract.ParsePlaces(places)
	if err != nil {
		panic(err)
	}
	return contract.CardPlaces{Key: key, Places: p}
}

// PAR-298 A1, A3, A4 (the files to filter), A7, A12: the same place is what git cannot merge.
func TestCompareFindsTheCardsThatChangeTheSamePlace(t *testing.T) {
	r := newPlacesRepo(t)
	r.write("main", map[string]string{"big.txt": lines(100, nil), "pkg/a.go": lines(10, nil), "last.txt": "one\ntwo", ".gitattributes": "list.md merge=union\n", "list.md": "- a\n"})
	compare := func(cards ...contract.CardPlaces) contract.Comparison {
		t.Helper()
		got, err := r.s.Compare(context.Background(), "demo", cards)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, c := range []struct {
		name        string
		mine, other []string
		clash       []string
	}{
		{"other lines of one file", []string{"big.txt:1-10"}, []string{"big.txt:50"}, nil},
		{"one line between", []string{"big.txt:10"}, []string{"big.txt:12"}, nil},
		{"lines that touch", []string{"big.txt:10"}, []string{"big.txt:11"}, []string{"big.txt"}},
		{"the same lines", []string{"big.txt:5-20"}, []string{"big.txt:20-30"}, []string{"big.txt"}},
		{"the same place said alike", []string{"big.txt:5"}, []string{"big.txt:5"}, []string{"big.txt"}},
		{"ranges out of order and overlapping", []string{"big.txt:60-70", "big.txt:3", "big.txt:65-66"}, []string{"big.txt:69"}, []string{"big.txt"}},
		{"a whole file", []string{"big.txt"}, []string{"big.txt:90"}, []string{"big.txt"}},
		{"two files", []string{"big.txt"}, []string{"pkg/a.go"}, nil},
		{"the same new file", []string{"pkg/new.go"}, []string{"pkg/new.go:1-9"}, []string{"pkg/new.go"}},
		{"both append", []string{"big.txt:101"}, []string{"big.txt:500"}, []string{"big.txt"}},
		{"the last line without a newline", []string{"last.txt:1"}, []string{"big.txt:1"}, nil},
		{"past the end and the last line", []string{"last.txt:9", "last.txt:2"}, []string{"last.txt:2"}, []string{"last.txt"}},
		{"a list main merges by union", []string{"list.md"}, []string{"list.md"}, nil},
	} {
		got := compare(card("DEMO-1", c.mine...), card("DEMO-2", c.other...))
		var files []string
		for _, x := range got.Clashes {
			if x.Card != "DEMO-2" {
				t.Errorf("%s: %v", c.name, x)
			}
			files = append(files, x.File)
		}
		if !slices.Equal(files, c.clash) || got.Folders != nil {
			t.Errorf("%s: %q, want %q (folders %q)", c.name, files, c.clash, got.Folders)
		}
	}

	// what a card's branch changed so far counts beside what it named
	r.write("card/DEMO-3", map[string]string{"big.txt": lines(100, map[int]string{80: "theirs"})})
	if got := compare(card("DEMO-1", "big.txt:80"), card("DEMO-3")); !slices.Equal(got.Clashes, []contract.Clash{{Card: "DEMO-3", File: "big.txt"}}) {
		t.Errorf("a branch: %v", got)
	}
	if got := compare(card("DEMO-1", "big.txt:10"), card("DEMO-3")); got.Clashes != nil {
		t.Errorf("another place than the branch changed: %v", got)
	}
	// each file once, however many commits of the other card it clashes with; several cards are all named
	got := compare(card("DEMO-1", "big.txt:80", "pkg/a.go"), card("DEMO-3", "big.txt:80"), card("DEMO-4", "pkg/a.go"))
	if !slices.Equal(got.Clashes, []contract.Clash{{Card: "DEMO-3", File: "big.txt"}, {Card: "DEMO-4", File: "pkg/a.go"}}) {
		t.Errorf("two cards: %v", got)
	}

	// A12: a folder is not a place, and holds nobody back; a path below a file is none either
	for _, folder := range []string{"pkg", "big.txt/x"} {
		got := compare(card("DEMO-1", folder), card("DEMO-2", "pkg/a.go", "big.txt"))
		if got.Clashes != nil || !slices.Equal(got.Folders, []string{folder}) {
			t.Errorf("%s: %v", folder, got)
		}
		if got := compare(card("DEMO-2", "pkg/a.go", "big.txt"), card("DEMO-1", folder)); got.Clashes != nil || got.Folders != nil {
			t.Errorf("behind %s: %v", folder, got)
		}
	}
}

// PAR-298 A1: a card that named nothing counts with its branch; a name git takes into no tree is left out; a file against a folder is reported by its own name.
func TestComparisonSurvivesWhatOtherCardsBring(t *testing.T) {
	r := newPlacesRepo(t)
	r.write("main", map[string]string{"a.txt": lines(20, nil)})
	r.write("card/DEMO-2", map[string]string{"a.txt": lines(20, map[int]string{3: "x"})})
	compare := func(cards ...contract.CardPlaces) []contract.Clash {
		t.Helper()
		got, err := r.s.Compare(context.Background(), "demo", cards)
		if err != nil {
			t.Fatalf("%v: %v", cards, err)
		}
		return got.Clashes
	}
	mine := card("DEMO-1", "a.txt:3")
	want := []contract.Clash{{Card: "DEMO-2", File: "a.txt"}}
	if got := compare(mine, contract.CardPlaces{Key: "DEMO-2"}); !slices.Equal(got, want) {
		t.Errorf("a branch without places: %v", got)
	}
	for _, odd := range []string{"git~1/x", ".git /x", ".git./x", "a\u2028b", "a\u0085b/c"} {
		other := contract.CardPlaces{Key: "DEMO-3", Places: []contract.Place{{Path: odd}}}
		if got := compare(mine, contract.CardPlaces{Key: "DEMO-2"}, other); !slices.Equal(got, want) {
			t.Errorf("beside %q: %v", odd, got)
		}
		compare(other, mine)
	}
	for _, c := range [][2]string{{"new", "new/b"}, {"new/b", "new"}} {
		if got := compare(card("DEMO-1", c[0]), card("DEMO-3", c[1])); !slices.Equal(got, []contract.Clash{{Card: "DEMO-3", File: "new"}}) {
			t.Errorf("%v: %v", c, got)
		}
	}
}

// PAR-298 A11, straight at the script: a place is a file name and line numbers, never run and never followed.
func TestCompareRefusesWhatIsNoPlace(t *testing.T) {
	r := newPlacesRepo(t)
	refs := git(t, r.repo, "for-each-ref")
	objects := git(t, r.repo, "count-objects", "-v")
	cwd := t.TempDir()
	run := func(records ...string) (string, error) {
		cmd := exec.Command(r.s.Script, "compare", r.repo)
		cmd.Dir = cwd
		cmd.Stdin = strings.NewReader(strings.Join(records, "\x00") + "\x00")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, bad := range []string{
		"P 0 0 ../x", "P 0 0 /etc/passwd", "P 0 0 -x", "P 0 0 .git/config", "P 0 0 a/.GIT/x", "P 0 0 a\nb", "P 0 0 a\tb", "P 0 0 a:b", "P 0 0 a//b", "P 0 0 a/", "P 0 0 ",
		"P a[$(touch PWNED)] 1 x", "P 1 a[$(touch PWNED)] x", "P 123456789012345678901234567890 1 x", "P 2 1 x", "P 0 5 x", "P 0 0 " + strings.Repeat("a", 100000),
		"C ../x", "C -x", "C $(touch PWNED)", "Z", "P 0 0 ok\nP 0 0 ../x",
	} {
		records := []string{"C DEMO-1", bad}
		if out, err := run(records...); err == nil || !strings.Contains(out, "not a place") {
			t.Errorf("%.60q was not refused: %v %.200q", bad, err, out)
		}
	}
	// a name that looks like a command is compared as a name
	for _, name := range []string{"x$(touch PWNED)", "x`touch PWNED`", "a b\\c", "*", "[a]", "--x/y", "a;touch PWNED"} {
		if strings.HasPrefix(name, "-") {
			continue
		}
		out, err := run("C DEMO-1", "P 0 0 "+name, "C DEMO-2", "P 1 1 "+name)
		if err != nil || out != "X\tDEMO-2\t"+name+"\n" {
			t.Errorf("%q: %v %q", name, err, out)
		}
	}
	filepath.Walk(cwd, func(p string, i os.FileInfo, err error) error {
		if err == nil && !i.IsDir() {
			t.Errorf("a file appeared: %s", p)
		}
		return nil
	})
	if _, err := os.Stat("PWNED"); err == nil {
		t.Error("PWNED exists")
	}
	if got := git(t, r.repo, "for-each-ref"); got != refs {
		t.Errorf("refs changed:\n%s", got)
	}
	if got := git(t, r.repo, "count-objects", "-v"); got != objects {
		t.Errorf("the comparison wrote into the repository:\n%s\nwas\n%s", got, objects)
	}
}

// PAR-298 A8, A10: what a merge of main settled by hand is shown whole, or the merge does not count as one that can be looked at alone.
func TestHandMergeShowsAllThatWasSettledOrSaysNot(t *testing.T) {
	base := map[string]string{"a.txt": lines(20, nil), "z.txt": lines(20, nil), ".gitattributes": "hidden.txt -diff\n", "hidden.txt": "h\n", "gone.txt": "g\n"}
	// each case: main changes a.txt line 5, the card too; the merge is settled by hand with what `settle` writes
	for _, c := range []struct {
		name   string
		main   func(w string)
		settle func(w string)
		merged bool
		says   []string
	}{
		{name: "a settled conflict", merged: true, says: []string{"Settled by hand", "+both"}},
		{name: "a padding file over 200000 bytes and a later line", settle: func(w string) {
			os.WriteFile(filepath.Join(w, "0pad.txt"), []byte(strings.Repeat("padding\n", 30000)), 0o644)
			os.WriteFile(filepath.Join(w, "z.txt"), []byte(lines(20, map[int]string{3: "slipped in"})), 0o644)
		}},
		{name: "a padding file over what the brief quotes and a later line", settle: func(w string) {
			os.WriteFile(filepath.Join(w, "0pad.txt"), []byte(strings.Repeat("padding\n", 3400)), 0o644)
			os.WriteFile(filepath.Join(w, "z.txt"), []byte(lines(20, map[int]string{3: "slipped in"})), 0o644)
		}},
		{name: "a binary file", settle: func(w string) { os.WriteFile(filepath.Join(w, "b.bin"), []byte("x\x00y"), 0o644) }},
		{name: "a file marked -diff", settle: func(w string) { os.WriteFile(filepath.Join(w, "hidden.txt"), []byte("changed\n"), 0o644) }},
		{name: "a deleted file kept without a word", main: func(w string) { os.Remove(filepath.Join(w, "gone.txt")) }},
		{name: "a line of another file", merged: true, says: []string{"+slipped in"}, settle: func(w string) {
			os.WriteFile(filepath.Join(w, "z.txt"), []byte(lines(20, map[int]string{3: "slipped in"})), 0o644)
		}},
	} {
		r := newPlacesRepo(t)
		r.write("main", base)
		card := map[int]string{5: "card"}
		seen := r.write("card/DEMO-1", map[string]string{"a.txt": lines(20, card), "gone.txt": "g\nmore\n"})
		r.on("main", func(w string) {
			os.WriteFile(filepath.Join(w, "a.txt"), []byte(lines(20, map[int]string{5: "main"})), 0o644)
			if c.main != nil {
				c.main(w)
			}
		})
		w := filepath.Join(t.TempDir(), "w")
		git(t, r.repo, "worktree", "add", "-q", "-f", w, "card/DEMO-1")
		exec.Command("git", "-C", w, "-c", "user.name=t", "-c", "user.email=t@t", "merge", "-q", "main").Run() // conflicts
		os.WriteFile(filepath.Join(w, "a.txt"), []byte(lines(20, map[int]string{5: "both"})), 0o644)
		if c.main != nil {
			os.WriteFile(filepath.Join(w, "gone.txt"), []byte("g\nmore\n"), 0o644)
		}
		if c.settle != nil {
			c.settle(w)
		}
		git(t, w, "add", "-A", "-f")
		git(t, w, "commit", "-qm", "merge")
		git(t, r.repo, "worktree", "remove", "--force", w)
		head := git(t, r.repo, "rev-parse", "card/DEMO-1")
		refs, objects := git(t, r.repo, "for-each-ref"), git(t, r.repo, "count-objects", "-v")
		hand, merged, err := r.s.HandMerge(context.Background(), "demo", head, seen)
		if err != nil || merged != c.merged {
			t.Errorf("%s: merged %v %v: %.400s", c.name, merged, err, hand)
		}
		for _, s := range c.says {
			if !strings.Contains(hand, s) {
				t.Errorf("%s: %q is not shown in %s", c.name, s, hand)
			}
		}
		if git(t, r.repo, "for-each-ref") != refs || git(t, r.repo, "count-objects", "-v") != objects {
			t.Errorf("%s: the repository was written to", c.name)
		}
		// nothing follows the pass: no merge to look at
		if _, merged, _ := r.s.HandMerge(context.Background(), "demo", head, head); merged {
			t.Errorf("%s: no commit is not a merge", c.name)
		}
		// a commit on top of the merge is not a merge
		if c.name == "a settled conflict" {
			after := r.write("card/DEMO-1", map[string]string{"z.txt": "new\n"})
			if _, merged, _ := r.s.HandMerge(context.Background(), "demo", after, seen); merged {
				t.Errorf("a plain commit was taken for a merge")
			}
			// a merge git makes by itself holds nothing settled by hand
			r.write("main", map[string]string{"other.txt": "o\n"})
			clean, _, _, err := r.s.Update(context.Background(), "demo", "DEMO-1")
			if err != nil {
				t.Fatal(err)
			}
			if hand, merged, err := r.s.HandMerge(context.Background(), "demo", clean, after); !merged || hand != "" || err != nil {
				t.Errorf("a clean merge: %v %q %v", merged, hand, err)
			}
		}
	}
}
