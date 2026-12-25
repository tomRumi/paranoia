package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
)

// The shared build cache (PAR-180) against a podman of files: `containers` holds what `inspect` answers (label|source|source|), `own` says this run's container exists,
// `fail` makes `run` fail.
type cacheWorld struct {
	t     *testing.T
	dir   string
	w     *Walls
	sp    contract.WakeSpec
	base  *Base
	err   error
	asked int
}

func newCacheWorld(t *testing.T) *cacheWorld {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
d=` + dir + `
echo "$@" >> $d/calls
case "$1" in
 ps) [ ! -f $d/containers ] || echo c1;;
 inspect) cat $d/containers;;
 container) [ -f $d/own ];;
 run) [ ! -f $d/fail ];;
esac
`
	stub := filepath.Join(dir, "podman")
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &cacheWorld{t: t, dir: dir, sp: wake("r1", "card1", "engineer", "start")}
	c.w = &Walls{Step: Step{Podman: stub, RunDir: filepath.Join(dir, "runs"), Instance: "ci"}}
	c.w.Base = func(context.Context, contract.WakeSpec) (*Base, error) { c.asked++; return c.base, c.err }
	for _, d := range []string{filepath.Join(c.w.Dir("r1"), "config"), filepath.Join(c.w.Workspace(c.sp), "state"), filepath.Join(c.w.Workspace(c.sp), "work")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func (c *cacheWorld) publish(id int64, folders ...string) {
	d := filepath.Join(c.dir, "buildcache", "p", strconv.FormatInt(id, 10))
	os.MkdirAll(filepath.Join(d, "0"), 0o700)
	c.base = &Base{ID: id, Dir: d, Folders: folders}
}

func (c *cacheWorld) place() int64 { return c.w.placeCache(context.Background(), c.sp) }

func (c *cacheWorld) args() []string {
	c.t.Helper()
	a, err := PodmanArgs([]string{"run", "-d"}, c.w.RunSpec(c.sp))
	if err != nil {
		c.t.Fatal(err)
	}
	return a
}

func (c *cacheWorld) state(p ...string) string {
	return filepath.Join(append([]string{c.w.Workspace(c.sp), "state"}, p...)...)
}

func (c *cacheWorld) layer(p ...string) string {
	return filepath.Join(append([]string{c.w.Workspace(c.sp), layersDir}, p...)...)
}

func put(t *testing.T, path, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func there(path string) bool { _, err := os.Lstat(path); return err == nil }

func TestARunWithNoBaseStartsAsBefore(t *testing.T) {
	c := newCacheWorld(t)
	before := c.w.Base
	c.w.Base = nil
	c.place()
	plain := c.args()
	c.w.Base = before
	if c.place() != 0 || !slices.Equal(plain, c.args()) {
		t.Fatalf("no base changed the container: %v", c.args())
	}
	c.err = errors.New("the database is away")
	if c.place() != 0 || !slices.Equal(plain, c.args()) {
		t.Fatal("a failing base lookup changed the container")
	}
	if there(c.layer()) {
		t.Error("a run without a base got a layers directory")
	}
}

func TestEachNamedFolderIsAnOverlayOnTheBase(t *testing.T) {
	c := newCacheWorld(t)
	c.publish(7, "/state/other/cache")
	if c.place() != 7 {
		t.Fatal("the base was not taken")
	}
	a := c.args()
	want := filepath.Join(c.base.Dir, "0") + ":/state/other/cache:O,upperdir=" + c.layer("7", "0", "upper") + ",workdir=" + c.layer("7", "0", "work")
	if !has(a, "-v", want) || !has(a, "--label", "ao.base=7") {
		t.Fatalf("want -v %s and the label: %v", want, a)
	}
	if !there(c.state("other", "cache")) {
		t.Error("the mount point was not made")
	}
}

func TestEveryNewMountClearsWhatAnEarlierRunLeft(t *testing.T) {
	c := newCacheWorld(t)
	outside := filepath.Join(c.dir, "outside")
	put(t, filepath.Join(outside, "cache", "keep"), "x")
	c.publish(1, "/state/go/cache")
	for range 2 {
		if err := os.RemoveAll(c.state("go")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, c.state("go")); err != nil {
			t.Fatal(err)
		}
		if c.place() != 1 {
			t.Fatal("no base")
		}
		if fi, err := os.Lstat(c.state("go")); err != nil || !fi.IsDir() {
			t.Fatalf("the link stayed: %v", err)
		}
		if !there(filepath.Join(outside, "cache", "keep")) {
			t.Fatal("a file outside the workspace was touched")
		}
		put(t, c.state("go", "cache", "planted"), "x")
		put(t, c.layer("1", "0", "upper", "own"), "x")
		c.place()
		if there(c.state("go", "cache", "planted")) {
			t.Fatal("a file left in the mount point stayed")
		}
		if !there(c.layer("1", "0", "upper", "own")) {
			t.Fatal("the agent's own layer of the same base went")
		}
	}
	c.publish(2, "/state/go/cache")
	c.place()
	if there(c.layer("1")) || !there(c.layer("2", "0", "upper")) {
		t.Error("a newer base starts with an empty layer and drops the old one")
	}
}

func TestNothingIsDeletedWhileAContainerHoldsTheWorkspace(t *testing.T) {
	c := newCacheWorld(t)
	c.publish(1, "/state/go/cache")
	c.place()
	put(t, c.layer("1", "0", "upper", "own"), "x")
	put(t, c.state("go", "cache", "f"), "x")
	held := filepath.Join(c.w.RunDir, filepath.Base(c.w.Workspace(c.sp)), "state")
	put(t, filepath.Join(c.dir, "containers"), "1|"+held+"|\n")

	c.publish(2, "/state/go/cache")
	if c.place() != 0 {
		t.Error("another container's workspace was mounted again")
	}
	put(t, filepath.Join(c.dir, "own"), "")
	c.w.writePlan("r1", cachePlan{Base: 1})
	if c.place() != 1 {
		t.Error("the run's own container keeps its base")
	}
	h, err := c.w.Holders(context.Background())
	if err != nil || !h.Bases[1] || !h.Workspaces[filepath.Base(c.w.Workspace(c.sp))] {
		t.Fatalf("holders %+v %v", h, err)
	}
	if _, err := Layers(c.w.RunDir, func(int64) bool { return true }, h, false); err != nil {
		t.Fatal(err)
	}
	isHeld := func(ws string) bool { return h.Workspaces[ws] }
	if _, err := SweepWorkspaces(c.w.RunDir, []string{"card1"}, nil, isHeld, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if !there(c.layer("1", "0", "upper", "own")) || !there(c.state("go", "cache", "f")) {
		t.Fatal("something of a held workspace was deleted")
	}
}

func TestLayersOfAnOldBaseAndOfADoneCardGo(t *testing.T) {
	c := newCacheWorld(t)
	c.publish(1, "/state/go/cache")
	c.place()
	put(t, c.layer("1", "0", "upper", "own"), strings.Repeat("x", 10000))
	sizes, err := Layers(c.w.RunDir, func(int64) bool { return false }, Holders{}, true)
	if err != nil || sizes[1] < 10000 {
		t.Fatalf("sizes %v %v", sizes, err)
	}
	if _, err := Layers(c.w.RunDir, func(id int64) bool { return id == 1 }, Holders{}, false); err != nil || there(c.layer("1")) {
		t.Fatalf("the stale layer stayed: %v", err)
	}
	c.place()
	put(t, c.state("go", "cache", "f"), "x")
	put(t, c.state("session"), "s")
	ws := filepath.Base(c.w.Workspace(c.sp))
	if _, err := dropCaches(c.w.RunDir, ws, false); err != nil {
		t.Fatal(err)
	}
	if there(c.layer()) || there(c.state("go", "cache")) || !there(c.state("session")) {
		t.Error("at Done the layers and the named folders go, the rest stays")
	}
}

func TestAStartThatFailsWithTheCacheIsTriedWithoutIt(t *testing.T) {
	c := newCacheWorld(t)
	c.publish(1, "/state/go/cache")
	c.place()
	put(t, filepath.Join(c.dir, "fail"), "")
	if err := c.w.Start(context.Background(), c.sp); err == nil {
		t.Fatal("the stub was meant to fail")
	}
	os.Remove(filepath.Join(c.dir, "fail"))
	if c.place() != 0 || strings.Contains(strings.Join(c.args(), " "), "upperdir") {
		t.Error("the next try mounts the cache again")
	}
}
