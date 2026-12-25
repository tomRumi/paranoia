package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
)

// PAR-180: two agents on one base of the shared build cache. What the first does to its cache folder stays in its own layer: the second and the base on the host are untouched.
func TestWallBaseIsReadOnlyToAgents(t *testing.T) {
	wd := wallWorld(t)
	dir := filepath.Join(wd.runDir, "buildcache", "wall", "1")
	t.Cleanup(func() { RemoveTree(wd.runDir, "buildcache") })
	put(t, filepath.Join(dir, "0", "keep"), "original")
	put(t, filepath.Join(dir, "0", "gone"), "original")
	wd.w.Base = func(context.Context, contract.WakeSpec) (*Base, error) {
		return &Base{ID: 1, Dir: dir, Folders: []string{"/state/go/cache"}}, nil
	}
	outside := filepath.Join(wd.runDir, "not-a-workspace")
	put(t, outside, "untouched")
	t.Cleanup(func() { os.Remove(outside) })
	const read = `c=/state/go/cache; echo "keep $(cat $c/keep)"; echo "gone $(cat $c/gone 2>/dev/null || echo deleted)"; echo "new $(cat $c/new 2>/dev/null || echo none)"; echo "layers $(find / -name upper -path '*layers*' 2>/dev/null | wc -l)"; `

	first := wd.prepare("rw", wd.env, nil, `c=/state/go/cache; echo changed > $c/keep; rm $c/gone; echo added > $c/new; `+read+
		`mv /state/go /state/moved && ln -s /work /state/go && echo "link made"`)
	got := lines(first.run(60 * time.Second))
	if got["keep"] != "changed" || got["gone"] != "deleted" || got["new"] != "added" || got["link"] != "made" {
		t.Fatalf("the first agent could not use its own layer: %v", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := wd.w.Remove(ctx, first.name); err != nil {
		t.Fatal(err)
	}

	// the same agent's next run on the card: its own layer is still there, and the link it left is gone
	again := first.sp
	again.RunKey, again.Name = first.name+"-b", first.name+"-b"
	again, err := wd.w.Prepare(ctx, again)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, stop := context.WithTimeout(context.Background(), 60*time.Second)
		defer stop()
		wd.w.Remove(c, again.Name)
		os.RemoveAll(filepath.Join(wd.runDir, again.Name))
	})
	if fi, err := os.Lstat(filepath.Join(wd.w.Workspace(again), "state", "go")); err != nil || !fi.IsDir() {
		t.Fatalf("the link in place of the mount point was followed or kept: %v", err)
	}
	put(t, filepath.Join(wd.runDir, again.Name, "config", "probe.sh"), read)
	p := &probe{w: wd, sp: again, name: again.Name}
	if got := lines(p.run(60 * time.Second)); got["keep"] != "changed" || got["new"] != "added" {
		t.Fatalf("the agent's own layer was lost between two runs: %v", got)
	}

	second := wd.prepare("ro", wd.env, nil, read)
	out := second.run(60 * time.Second)
	if got := lines(out); got["keep"] != "original" || got["gone"] != "original" || got["new"] != "none" || got["layers"] != "0" {
		t.Fatalf("the second agent does not see the base as published: %q", out)
	}
	for f, want := range map[string]string{filepath.Join(dir, "0", "keep"): "original", filepath.Join(dir, "0", "gone"): "original", outside: "untouched"} {
		if b, err := os.ReadFile(f); err != nil || strings.TrimSpace(string(b)) != want {
			t.Errorf("%s changed: %q %v", f, b, err)
		}
	}
	if there(filepath.Join(dir, "0", "new")) {
		t.Error("an agent added a file to the base")
	}
}
