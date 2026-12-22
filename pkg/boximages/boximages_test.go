package boximages

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// fakePodman is a podman whose images are files in a directory (<dir>/img/<ref with / and : as _> holding the recipe label) and which logs every build to <dir>/built.
func fakePodman(t *testing.T) (podman, dir string) {
	t.Helper()
	dir = t.TempDir()
	os.MkdirAll(filepath.Join(dir, "img"), 0o700)
	script := `#!/bin/sh
D=` + dir + `
key() { echo "$1" | tr '/:' '__'; }
case "$1 $2" in
"image inspect") ref=$5; f=$D/img/$(key "$ref"); [ -f "$f" ] || { echo "no such image $ref" >&2; exit 125; }; cat "$f"; exit 0;;
esac
case "$1" in
build) shift; while [ $# -gt 0 ]; do case "$1" in -t) ref=$2; shift;; --label) lab=${2#ao.recipe=}; shift;; esac; shift; done
  echo "$lab" > "$D/img/$(key "$ref")"; echo "$ref" >> "$D/built"; exit 0;;
run) exit 0;;
esac
echo "unexpected podman call: $*" >&2; exit 99
`
	podman = filepath.Join(dir, "podman")
	if err := os.WriteFile(podman, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return podman, dir
}

func has(t *testing.T, dir, ref, recipe string) {
	t.Helper()
	os.WriteFile(filepath.Join(dir, "img", strings.NewReplacer("/", "_", ":", "_").Replace(ref)), []byte(recipe+"\n"), 0o600)
}

func built(dir string) []string {
	raw, _ := os.ReadFile(filepath.Join(dir, "built"))
	return strings.Fields(string(raw))
}

func manifest(lines string) fstest.MapFS {
	return fstest.MapFS{
		"tools/images.txt":            {Data: []byte(lines)},
		"tools/browser.Containerfile": {Data: []byte("FROM debian\n")},
		"tools/build.Containerfile":   {Data: []byte("ARG BASE=debian\nFROM ${BASE}\n")},
	}
}

const twoTags = "localhost/ao-tools-browser:1 browser.Containerfile - browser the browser\nlocalhost/ao-tools-build:1 build.Containerfile - tools the helper\nlocalhost/ao-tools-build:2 build.Containerfile localhost/ao-tools-browser:1 tools,browser the agents\n"

// The review of PR #48 (finding 3): the image list was written twice, once in the build's --if-missing loop and once in the build's own loops, so a tag bump in the code and
// the build left --if-missing saying "all present" on a box that had only the old tags, and every card blocked. Now the one list is images.txt: a new tag is missing on a
// box that has the old ones, and the build builds it, and only it.
func TestATagBumpIsBuiltOnABoxThatHasTheOldTags(t *testing.T) {
	old, err := parse(manifest(twoTags), "tools")
	if err != nil {
		t.Fatal(err)
	}
	podman, dir := fakePodman(t)
	for _, im := range old {
		has(t, dir, im.Ref, im.Recipe)
	}
	bumped, err := parse(manifest(twoTags+"localhost/ao-tools-build:3 build.Containerfile localhost/ao-tools-browser:1 tools,browser the agents\n"), "tools")
	if err != nil {
		t.Fatal(err)
	}
	b := &Box{Podman: podman, list: bumped}
	sts, err := b.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := NotReady(sts); got != "not built: localhost/ao-tools-build:3" {
		t.Fatalf("the new tag must be the one thing missing: %q", got)
	}
	var log strings.Builder
	if err := b.Build(context.Background(), &log, false); err != nil {
		t.Fatal(err)
	}
	if got := built(dir); len(got) != 1 || got[0] != "localhost/ao-tools-build:3" {
		t.Fatalf("only the new tag is built, got %v\n%s", got, log.String())
	}
	if sts, _ = b.State(context.Background()); NotReady(sts) != "" {
		t.Fatalf("after the build every image is current: %q", NotReady(sts))
	}
}

// The review's non-blocking finding: a Containerfile changed under the same tag was never rebuilt. The recipe's hash is the image's label, so it is stale, and so is every image
// built on it; the others are left as they are.
func TestAChangedRecipeWithTheSameTagIsRebuiltWithWhatIsBuiltOnIt(t *testing.T) {
	podman, dir := fakePodman(t)
	before, _ := parse(manifest(twoTags), "tools")
	for _, im := range before {
		has(t, dir, im.Ref, im.Recipe)
	}
	m := manifest(twoTags)
	m["tools/browser.Containerfile"] = &fstest.MapFile{Data: []byte("FROM debian\nRUN echo newer\n")}
	after, _ := parse(m, "tools")
	b := &Box{Podman: podman, list: after}
	sts, _ := b.State(context.Background())
	want := map[string]string{"localhost/ao-tools-browser:1": "stale", "localhost/ao-tools-build:1": "ok", "localhost/ao-tools-build:2": "stale"}
	for _, s := range sts {
		if want[s.Ref] != s.State {
			t.Fatalf("%s: want %s, got %s", s.Ref, want[s.Ref], s.State)
		}
	}
	if err := b.Build(context.Background(), &strings.Builder{}, false); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(built(dir), " "); got != "localhost/ao-tools-browser:1 localhost/ao-tools-build:2" {
		t.Fatalf("the changed recipe and what is built on it, bases first: %q", got)
	}
}

// A box that has every image as its recipe says builds nothing (a deploy never rebuilds what is there), and a fresh box builds them all, bases first.
func TestAFreshBoxBuildsEverythingAndACurrentOneNothing(t *testing.T) {
	podman, dir := fakePodman(t)
	list, _ := parse(manifest(twoTags), "tools")
	b := &Box{Podman: podman, list: list}
	if err := b.Build(context.Background(), &strings.Builder{}, false); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(built(dir), " "); got != "localhost/ao-tools-browser:1 localhost/ao-tools-build:1 localhost/ao-tools-build:2" {
		t.Fatalf("a fresh box builds every image, bases first: %q", got)
	}
	os.Remove(filepath.Join(dir, "built"))
	if err := b.Build(context.Background(), &strings.Builder{}, false); err != nil {
		t.Fatal(err)
	}
	if got := built(dir); len(got) != 0 {
		t.Fatalf("a current box builds nothing: %v", got)
	}
}

// The list is read strictly: a base that is not an earlier image, an unknown check or a missing Containerfile is a broken release, said in words.
func TestTheListRefusesWhatItCannotBuild(t *testing.T) {
	for line, want := range map[string]string{
		"localhost/a:1 build.Containerfile localhost/b:1 tools x\n": "is not an image listed above it",
		"localhost/a:1 build.Containerfile - smell x\n":             "no check",
		"localhost/a:1 none.Containerfile - tools x\n":              "none.Containerfile",
		"localhost/a:1 build.Containerfile - tools\n":               "want <ref>",
	} {
		if _, err := parse(manifest(line), "tools"); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: want an error saying %q, got %v", line, want, err)
		}
	}
}

// The release's own list reads, and it holds the images the product names: the git helper's and the system environments' (gate box-images-built.sh holds the rest).
func TestTheReleasesListReads(t *testing.T) {
	all, err := List()
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"localhost/ao-tools-build:1", "localhost/ao-tools-build:2", "localhost/ao-tools-review:2", "localhost/ao-tools-browser:1"} {
		if !Has(ref) {
			t.Fatalf("%s is not in images.txt (%d images)", ref, len(all))
		}
	}
}
