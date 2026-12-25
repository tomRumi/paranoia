package launcher

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// T-WALL: the sign-in container on real podman and squid. It reaches its listed host only, holds no secret and no mount but the harness, and nothing of it is left. It carries
// the label ao.signin and not ao.instance, which walls.sh does not count, so it counts its own leftovers.
func TestWallSignIn(t *testing.T) {
	wd := wallWorld(t)
	b := &SignInBox{Walls: wd.w, Image: wd.py, Harness: func(context.Context) (string, error) { return wd.harness, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := b.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	const py = `import os, sys, urllib.request
line = sys.stdin.readline().strip()
for u in ["http://allowed.wall.test:8080/", "http://denied.wall.test:8080/"]:
    try:
        print(u, urllib.request.urlopen(u, timeout=8).status)
    except Exception as e:
        print(u, getattr(e, "code", type(e).__name__))
print("input", line)
print("mounts", sorted(os.listdir("/run/secrets")) if os.path.isdir("/run/secrets") else [], os.path.exists("/run/factory"), os.path.exists("/work/.git"))
print("uid", os.getuid())`
	p, err := b.Start(ctx, "ao-signin-wall-login", 1, []string{"allowed.wall.test"}, []string{"PYTHONUNBUFFERED=1"}, []string{"python3", "-c", py})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	io.WriteString(p, "typed\n")
	out, _ := io.ReadAll(p)
	if exit, err := p.Wait(); err != nil || exit != 0 {
		t.Fatalf("exit %d %v: %s", exit, err, out)
	}
	for _, want := range []string{"allowed.wall.test:8080/ 200", "denied.wall.test:8080/ 403", "input typed", "mounts [] False False"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("want %q in:\n%s", want, out)
		}
	}
	if strings.Contains(string(out), "uid 0") {
		t.Error("it runs as root")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"ps", "-a", "--filter", "label=ao.signin=ci-wall", "--format", "{{.Names}}"}, {"network", "ls", "--filter", "name=aonet-ao-signin-", "--format", "{{.Name}}"}} {
		if left, err := wd.w.Pod(ctx, args...); err != nil || strings.TrimSpace(left) != "" {
			t.Errorf("left (%v): %q %v", args[:2], left, err)
		}
	}
	if lists, _ := os.ReadDir(wd.w.Net.ListsDir); len(lists) > 0 {
		for _, l := range lists {
			if b, _ := os.ReadFile(wd.w.Net.ListsDir + "/" + l.Name()); l.Name() != "never.list" && strings.Contains(string(b), "allowed.wall.test") {
				t.Errorf("the list %s is left", l.Name())
			}
		}
	}
}
