package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/diskguard"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/launcher"
)

// The real gitsync.sh runs; only podman is a stand-in that runs the helper's shell on this machine (test code, as pkg/gitsync's).
const hostPodman = `#!/usr/bin/env bash
set -e
[ "$1" != image ] || exit 0
while [ "$1" != sh ]; do
  case $1 in
    -v) IFS=: read -r src dst _ <<<"$2"; case $dst in /in) in=$src ;; /out) out=$src ;; /work) work=$src ;; /repo) repo=$src ;; esac; shift ;;
    -e) export "${2?}"; shift ;;
  esac
  shift
done
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
code=$3; code=${code//\/tmp\//$tmp/}; code=${code//\/out\//$out/}; code=${code//cd \/in/cd $in}
[ -z "${repo:-}" ] || { code=${code//cd \/work/cd $work}; code=${code//\/repo/$repo}; }
sh -c "$code"
`

// endlessBox is one running container, until it is stopped.
type endlessBox struct{ stopped bool }

func (b *endlessBox) Inspect(context.Context, string) (contract.ContainerState, error) {
	if b.stopped {
		return contract.ContainerState{Exists: true, Status: "exited", ExitCode: 143}, nil
	}
	return contract.ContainerState{Exists: true, Status: "running"}, nil
}
func (b *endlessBox) Stop(context.Context, string, time.Duration) error { b.stopped = true; return nil }
func (b *endlessBox) Kill(context.Context, string) error                { b.stopped = true; return nil }
func (*endlessBox) Writable(context.Context, string) ([]diskguard.Folder, string, error) {
	return nil, "", nil
}

// PAR-30 A4: a run ended for filling the disk leaves one committed and one uncommitted file. The committed one is in the project's repository, nothing is deleted, and the next run
// of the agent on the card finds both.
func TestWhatARunEndedForTheDiskHadSavedIsThereForTheNext(t *testing.T) {
	ctx, pool := seeded(t, "rw", 904)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(hostPodman), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	script, _ := filepath.Abs("../../ops/git/gitsync.sh")
	gs := &gitsync.Store{Script: script, Dir: t.TempDir(), Image: "unused"}
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "notes.txt"), []byte("first line\n"), 0o644)
	if err := gs.Init(ctx, "demo", src); err != nil {
		t.Fatal(err)
	}
	var key, uid, name string
	var id int64
	if err := pool.QueryRow(ctx, `SELECT p.prefix||'-'||c.no, c.uid::text, r.id, r.container_name FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id JOIN ao.projects p ON p.id=c.project_id WHERE r.run_key='k-rw'`).Scan(&key, &uid, &id, &name); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.runs SET status='running' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	step := &launcher.Step{RunDir: t.TempDir()}
	workspace := step.Workspace(contract.WakeSpec{CardUID: uid, Agent: "engineer"})
	work := filepath.Join(workspace, "work")
	if err := os.MkdirAll(work, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := gs.Prepare(ctx, "demo", key, work, false); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(step.RunDir, name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := diskguard.Start(ctx, step.RunDir, name, []diskguard.Folder{{Path: workspace, Name: "/work"}}); err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	os.WriteFile(filepath.Join(work, "committed.txt"), []byte("saved and committed\n"), 0o644)
	git(work, "add", "committed.txt")
	git(work, "commit", "-qm", "the work so far")
	os.WriteFile(filepath.Join(work, "uncommitted.txt"), make([]byte, 2<<20), 0o644)

	box := &endlessBox{}
	g := &diskguard.Guard{DB: pool, Box: box, RunDir: step.RunDir, Line: func(context.Context) int { return 80 },
		Disk: func() (diskguard.Disk, error) { return diskguard.Disk{Percent: 90, Used: 9 << 20, Free: 1 << 20}, nil }}
	if err := g.Look(ctx); err != nil {
		t.Fatal(err)
	}
	if !box.stopped {
		t.Fatal("the run was not ended")
	}

	err := workBack(pool, gs, step, nil)(ctx, name)
	if err == nil || !strings.Contains(err.Error(), "what it committed") || !strings.Contains(err.Error(), "uncommitted.txt") {
		t.Fatalf("what is left is not said: %v", err)
	}
	repo, _ := gs.Repo("demo")
	if got := git(repo, "ls-tree", "--name-only", "card/"+key); !strings.Contains(got, "committed.txt") || strings.Contains(got, "uncommitted.txt") {
		t.Fatalf("the project's repository holds %q", got)
	}
	next := filepath.Join(step.Workspace(contract.WakeSpec{CardUID: uid, Agent: "engineer"}), "work")
	if _, err := gs.Prepare(ctx, "demo", key, next, false); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"committed.txt", "uncommitted.txt"} {
		if _, err := os.Stat(filepath.Join(next, f)); err != nil {
			t.Fatalf("the next run does not find %s: %v", f, err)
		}
	}
}
