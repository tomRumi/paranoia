package diskguard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/runlimit"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// Real containers on a small filesystem that is really filling (ci/features/runs/disk-full.sh): the one that writes without end is stopped, the other keeps running.
func TestARealContainerOnASmallDisk(t *testing.T) {
	small := os.Getenv("AO_DISK_SMALL")
	if small == "" {
		t.Skip("AO_DISK_SMALL names no folder on a small filesystem")
	}
	ctx := context.Background()
	runDir, err := os.MkdirTemp(small, "diskguard")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(runDir) })
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','system') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}

	step := &launcher.Step{RunDir: runDir}
	// 10 MB a second, so the look sees the disk filling and not already full
	scripts := map[string]string{
		"filler": "while true; do dd if=/dev/zero bs=1M count=2 >>/work/big 2>/dev/null; sleep 0.2; done",
		"quiet":  "dd if=/dev/zero of=/work/one bs=1M count=1 2>/dev/null; sleep 600",
	}
	ids, names := map[string]int64{}, map[string]string{}
	for i, kind := range []string{"filler", "quiet"} {
		name := fmt.Sprintf("ao-disktest-%s-%d", kind, os.Getpid())
		names[kind] = name
		work := filepath.Join(runDir, name, "work")
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := Start(ctx, runDir, name, []Folder{{Path: work, Name: "/work"}}); err != nil {
			t.Fatal(err)
		}
		// replica: the row needs no agent, environment or provider behind it
		if _, err := pool.Exec(ctx, fmt.Sprintf(`SET session_replication_role = replica;
			INSERT INTO ao.runs(run_key, kind, agent_id, status, phase, mode, agent_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
			VALUES ('disk:%d', 'check', 1, 'running', 'work', 'rw', 1, 1, 'x', 1, 1, 'x', 'high', '%s');
			SET session_replication_role = origin`, i, name)); err != nil {
			t.Fatal(err)
		}
		var id int64
		if err := pool.QueryRow(ctx, `SELECT id FROM ao.runs WHERE container_name=$1`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[kind] = id
		t.Cleanup(func() { step.Pod(context.Background(), "rm", "-f", "-v", "-t", "0", name) })
		if out, err := step.Pod(ctx, "run", "-d", "--name", name, "--network", "none", "--user", "0", "-v", work+":/work", "localhost/aoci-env:1", "sh", "-c", scripts[kind]); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}

	g := &Guard{DB: pool, Box: Podman{Step: step}, RunDir: runDir, Line: func(context.Context) int { return 1 }}
	var hit []byte
	for until := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
		if err := g.Look(ctx); err != nil {
			t.Fatal(err)
		}
		st, err := step.Inspect(ctx, names["filler"])
		if err != nil {
			t.Fatal(err)
		}
		if st.Status == "exited" || st.Status == "stopped" {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("the filler was not stopped: %+v", st)
		}
	}
	if err := pool.QueryRow(ctx, `SELECT limit_hit FROM ao.runs WHERE id=$1`, ids["filler"]).Scan(&hit); err != nil {
		t.Fatal(err)
	}
	if h := runlimit.Parse(hit); h == nil || !h.Disk || h.DiskFolder != "/work" {
		t.Fatalf("%s", hit)
	}
	if st, err := step.Inspect(ctx, names["quiet"]); err != nil || st.Status != "running" {
		t.Fatalf("the other run: %+v %v", st, err)
	}
	if fi, err := os.Stat(filepath.Join(runDir, names["filler"], "work", "big")); err != nil || fi.Size() == 0 {
		t.Fatalf("its file is not kept: %v", err)
	}
}
