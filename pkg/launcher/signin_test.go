package launcher

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeSignInPodman keeps networks as files, logs every call, and plays `run` as a program that echoes one line of its input.
func fakeSignInPodman(t *testing.T) (w *Walls, dir string) {
	dir = t.TempDir()
	stub := filepath.Join(dir, "podman")
	script := `#!/bin/sh
d=` + dir + `
echo "$*" >> $d/calls
case "$1 $2" in
"image exists") exit 0;;
"network inspect") [ -f $d/net-$3 ] && cat $d/net-$3 && exit 0; exit 1;;
"network create") for a in "$@"; do case "$prev" in --subnet) s=$a;; esac; prev=$a; done; echo "$s" > $d/net-$prev; exit 0;;
"network connect"|"network disconnect") exit 0;;
"network rm") rm -f $d/net-$3; exit 0;;
"network ls") for f in $d/net-*; do [ -f $f ] && echo ${f#$d/net-}; done; exit 0;;
"ps -a") cat $d/containers 2>/dev/null; exit 0;;
esac
case $1 in
run) read line; echo "got $line"; exit 7;;
rm) exit 0;;
esac
echo "unexpected: $*" >&2; exit 3
`
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Walls{Step: Step{Podman: stub, Instance: "test"}, Net: NetConfig{Base: "10.90", First: 7, Last: 9, Squid: "ao-squid", ListsDir: dir},
		Never: func(context.Context) ([]string, error) { return []string{"never.example"}, nil }}, dir
}

func TestSignInContainer(t *testing.T) {
	w, dir := fakeSignInPodman(t)
	b := &SignInBox{Walls: w, Image: "img:1", Harness: func(context.Context) (string, error) { return dir, nil }}
	ctx := context.Background()
	calls := func() string { c, _ := os.ReadFile(filepath.Join(dir, "calls")); return string(c) }
	if err := b.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Start(ctx, "ao-signin-abc-login", 4, []string{"never.example"}, nil, []string{"true"}); err == nil || strings.Contains(calls(), "network create") || strings.Contains(calls(), "run ") {
		t.Fatalf("a never-listed host must stop it before anything is made: %v\n%s", err, calls())
	}
	p, err := b.Start(ctx, "ao-signin-abc-login", 4, []string{"api.example"}, []string{"A=1"}, []string{"prog", "x"})
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := os.ReadFile(w.listFile(7)); string(list) != "api.example\n" {
		t.Fatalf("the list: %q", list)
	}
	io.WriteString(p, "hello\n")
	p.CloseInput()
	out, _ := io.ReadAll(p)
	if exit, err := p.Wait(); err != nil || exit != 7 || string(out) != "got hello\n" {
		t.Fatalf("%q %d %v", out, exit, err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	var run string
	for _, l := range strings.Split(calls(), "\n") {
		if strings.HasPrefix(l, "run ") {
			run = l
		}
	}
	for _, want := range []string{"--rm -i --name ao-signin-4-abc-login --network aonet-ao-signin-4-abc-login", "--label ao.signin=test", "--log-driver none", "--read-only", "--cap-drop ALL",
		"-v " + dir + ":/opt/harness:ro", "-e A=1", "img:1 prog x"} {
		if !strings.Contains(run+" ", want) {
			t.Errorf("run lacks %q: %s", want, run)
		}
	}
	if strings.Count(run, " -v ") != 1 || strings.Contains(run, "--secret") {
		t.Errorf("only the harness is mounted, and no secret: %s", run)
	}
	if !strings.Contains(calls(), "rm -f -v -t 0 --ignore ao-signin-4-abc-login") || !strings.Contains(calls(), "network rm aonet-ao-signin-4-abc-login") {
		t.Errorf("not removed:\n%s", calls())
	}
	if _, err := os.Stat(w.listFile(7)); err == nil {
		t.Error("the list is left")
	}

	// what an earlier start left: a container and its network, and a network alone (--rm removed its container); a run's network is not touched
	c, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	os.WriteFile(filepath.Join(dir, "containers"), []byte("ao-signin-4-aaa-login\n"), 0o644)
	for i, n := range []string{"aonet-ao-signin-4-aaa-login", "aonet-ao-signin-9-bbb-proof", "aonet-ao-card-x-a1"} {
		os.WriteFile(filepath.Join(dir, "net-"+n), []byte("10.90."+string(rune('7'+i))+".0/24\n"), 0o644)
	}
	who, err := b.Cleanup(c)
	slices.Sort(who)
	if err != nil || !slices.Equal(who, []int64{4, 9}) {
		t.Fatalf("%v %v\n%s", who, err, calls())
	}
	left, _ := filepath.Glob(filepath.Join(dir, "net-*"))
	if len(left) != 1 || !strings.HasSuffix(left[0], "ao-card-x-a1") {
		t.Fatalf("left: %v", left)
	}
}
