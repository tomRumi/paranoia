package imagebuild

import (
	"bufio"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// The shipped stacks read, build on each other in order, name their last stage after themselves, and start only from the pinned bases of ops/pins.txt; the browser stack carries
// the runtime's label and its own.
func TestStacksShippedArePinnedAndLayered(t *testing.T) {
	all, err := Stacks()
	if err != nil {
		t.Fatal(err)
	}
	if got := stackNames(all); !slices.Equal(got, []string{"runtime", "browser"}) {
		t.Fatalf("stacks %v, want runtime then browser (browser builds on runtime)", got)
	}
	pipe := regexp.MustCompile(`[^|]\|[^|]`)
	pins := pinsFile(t)
	pinned := []string{pins["IMG_DEBIAN"], pins["IMG_NODE"]}
	for _, s := range all {
		for _, b := range s.Bases {
			if !slices.Contains(pinned, b) {
				t.Errorf("stack %s starts from %s, which is not a pin of ops/pins.txt (IMG_DEBIAN, IMG_NODE)", s.Name, b)
			}
		}
		if err := CheckBases(s.Bases, nil); err != nil {
			t.Errorf("stack %s: %v", s.Name, err)
		}
		if err := CheckContainerfile(Compose(s, ""), s.Bases); err != nil {
			t.Errorf("stack %s, composed with an empty part, fails the pre-check: %v", s.Name, err)
		}
		if len(s.Hosts) == 0 {
			t.Errorf("stack %s: no build hosts", s.Name)
		}
		for _, l := range strings.Split(s.Text, "\n") { // R5-1 (run 5): a pipe in a RUN hides the failure of the step before it (the shell reports a pipe's last command)
			if l = strings.TrimSpace(l); !strings.HasPrefix(l, "#") && pipe.MatchString(l) {
				t.Errorf("stack %s pipes a step's output: %.80s", s.Name, l)
			}
		}
	}
	b, _ := StackNamed("browser")
	if !strings.HasPrefix(b.Text, all[0].Text) || !slices.Contains(b.Hosts, "snapshot.debian.org") || !slices.Contains(b.Hosts, "storage.googleapis.com") || len(b.Bases) != 2 {
		t.Errorf("browser does not carry the runtime's text, hosts and base: hosts %v bases %v", b.Hosts, b.Bases)
	}
	if !strings.Contains(b.Text, `ao.tools="playwright"`) {
		t.Error("the browser stack does not label the playwright tool server it carries")
	}
	if _, err := StackNamed("nope"); err == nil || !strings.Contains(err.Error(), "runtime, browser") {
		t.Errorf("an unknown stack: %v", err)
	}
}

// CheckContainerfile with a stack stage: a project's part starts FROM stack (or a stage of the stack), declares only its own bases, and is refused in words, with its own
// line numbers, when it names an image that is neither.
func TestCheckPartOnAStack(t *testing.T) {
	s, err := StackNamed("runtime")
	if err != nil {
		t.Fatal(err)
	}
	own := "reg.example.test/tools@sha256:" + strings.Repeat("a", 64)
	for _, part := range []string{EmptyPart, "FROM stack\nRUN true\n", "FROM runtime\nCOPY --from=" + own + " /x /x\n"} {
		if err := CheckPart(part, s, []string{own}); err != nil {
			t.Errorf("%q on the runtime stack: %v", part, err)
		}
		if err := CheckContainerfile(Compose(s, part), union(s.Bases, []string{own})); err != nil {
			t.Errorf("%q composed: %v", part, err)
		}
	}
	err = CheckPart("# mine\nFROM localhost/other:1\nRUN true\n", s, nil)
	if err == nil || !strings.Contains(err.Error(), "line 2:") || !strings.Contains(err.Error(), "not one of the declared base images") {
		t.Errorf("a part FROM a box image: %v", err)
	}
	if err := CheckPart("FROM browser\n", s, nil); err == nil {
		t.Error("a part on the runtime stack named the browser stage, which that stack does not have")
	}
	if err := CheckContainerfile("FROM stack\n", s.Bases); err == nil {
		t.Error("FROM stack without its stack passed the whole-recipe check (the binary before 0734 must refuse a stacked recipe in words)")
	}
	// a stacked recipe declares no base of its own; a whole recipe must
	if _, err := (Recipe{Stack: "runtime", File: EmptyPart}).check(nil); err != nil {
		t.Errorf("a stacked recipe with no bases of its own: %v", err)
	}
	if _, err := (Recipe{File: "FROM x\n"}).check(nil); err == nil {
		t.Error("a whole recipe with no declared base passed")
	}
	if _, err := (Recipe{Stack: "gone", File: EmptyPart}).check(nil); err == nil || !strings.Contains(err.Error(), "ships no stack") {
		t.Errorf("a stack the release does not ship: %v", err)
	}
}

// A stack must name its last stage after itself, and stacks that build on each other in a circle are refused.
func TestReadStacksRefusesBadLayouts(t *testing.T) {
	base := "FROM reg.example.test/b@sha256:" + strings.Repeat("b", 64)
	bad := map[string]fstest.MapFS{
		"unnamed": {"s/a/Containerfile": {Data: []byte(base + "\n")}},
		"circle":  {"s/a/Containerfile": {Data: []byte("FROM b AS a\n")}, "s/b/Containerfile": {Data: []byte("FROM a AS b\n")}},
	}
	for name, fsys := range bad {
		if _, err := readStacks(fsys, "s"); err == nil {
			t.Errorf("%s: read without an error", name)
		}
	}
	got, err := readStacks(fstest.MapFS{"s/a/Containerfile": {Data: []byte(base + " AS a\n")}, "s/z/Containerfile": {Data: []byte("FROM a AS z\n")}, "s/z/hosts": {Data: []byte("h.example.test\n")}}, "s")
	if err != nil || len(got) != 2 || got[1].Name != "z" || !strings.HasPrefix(got[1].Text, base) || got[0].SHA == got[1].SHA {
		t.Fatalf("a stack on another: %+v %v", got, err)
	}
}

func pinsFile(t *testing.T) map[string]string {
	f, err := os.Open("../../ops/pins.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok && !strings.HasPrefix(k, "#") {
			out[k] = v
		}
	}
	return out
}
