package diskguard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// The stops that do not go as expected (PAR-30).

// rbox: containers that stop when asked, unless told otherwise.
type rbox struct {
	up          map[string]bool
	stops       map[string]int
	stopFails   int  // so many Stop calls fail
	stopLate    bool // the first Stop ends the container, but reports late: the Inspect right after it fails once
	inspectFail int
	vol         map[string]string
}

func (b *rbox) Inspect(_ context.Context, n string) (contract.ContainerState, error) {
	if b.inspectFail > 0 {
		b.inspectFail--
		return contract.ContainerState{}, errors.New("podman inspect: no usable answer")
	}
	if b.up[n] {
		return contract.ContainerState{Exists: true, Status: "running"}, nil
	}
	return contract.ContainerState{Exists: true, Status: "exited"}, nil
}
func (b *rbox) Stop(_ context.Context, n string, _ time.Duration) error {
	b.stops[n]++
	if b.stopFails > 0 {
		b.stopFails--
		return errors.New("podman stop: timed out")
	}
	b.up[n] = false
	if b.stopLate {
		b.stopLate, b.inspectFail = false, 1
	}
	return nil
}
func (b *rbox) Kill(c context.Context, n string) error { return b.Stop(c, n, 0) }
func (b *rbox) Writable(_ context.Context, n string) ([]Folder, string, error) {
	if p := b.vol[n]; p != "" {
		return []Folder{{Path: p, Name: "the volume at /data"}}, "", nil
	}
	return nil, "", nil
}

type rig struct {
	pool *pgxpool.Pool
	box  *rbox
	g    *Guard
	dir  string
	d    Disk
}

func newRig(t *testing.T) *rig {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','system') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	r := &rig{pool: pool, dir: t.TempDir(), box: &rbox{up: map[string]bool{}, stops: map[string]int{}, vol: map[string]string{}}, d: Disk{Percent: 95, Used: 95 << 20, Free: 5 << 20}}
	r.restart()
	for i, n := range []string{"filler", "other"} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`SET session_replication_role = replica;
			INSERT INTO ao.runs(run_key, kind, agent_id, status, phase, mode, agent_version_id, env_version_id, image_digest, harness_version_id, provider_id, model, effort, container_name)
			VALUES ('disk:%d', 'check', 1, 'running', 'work', 'rw', 1, 1, 'x', 1, 1, 'x', 'high', '%s'); SET session_replication_role = origin`, i, n)); err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(r.dir, n, "work"), 0o755)
		start(t, r.dir, n)
		r.box.up[n] = true
	}
	return r
}
func (r *rig) restart() {
	r.g = &Guard{DB: r.pool, Box: r.box, RunDir: r.dir, Line: func(context.Context) int { return 90 }, Disk: func() (Disk, error) { return r.d, nil }}
}
func (r *rig) look(t *testing.T, n int) {
	for range n {
		if err := r.g.Look(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOnlyTheFillerIsEndedAndStaysTheOnlyOne(t *testing.T) {
	r := newRig(t)
	put(t, filepath.Join(r.dir, "filler", "work", "f"), 10<<10)
	put(t, filepath.Join(r.dir, "other", "work", "f"), 8<<10)
	r.look(t, 6)
	if r.box.stops["filler"] != 1 || r.box.stops["other"] != 0 {
		t.Fatalf("%v", r.box.stops)
	}
}

func TestAStopSeenOneLookLaterStillCountsTheOthersAgain(t *testing.T) {
	r := newRig(t)
	put(t, filepath.Join(r.dir, "filler", "work", "f"), 10<<10)
	put(t, filepath.Join(r.dir, "other", "work", "f"), 8<<10)
	r.box.stopLate = true
	r.look(t, 6)
	if r.box.stops["other"] != 0 {
		t.Fatalf("the second, innocent run was ended for what it wrote before the stop: %v", r.box.stops)
	}
}

func TestARestartBetweenTheStopAndTheCountEndsNoOtherRun(t *testing.T) {
	r := newRig(t)
	put(t, filepath.Join(r.dir, "filler", "work", "f"), 10<<10)
	put(t, filepath.Join(r.dir, "other", "work", "f"), 8<<10)
	r.pool.Exec(context.Background(), `UPDATE ao.runs SET limit_hit='{"disk":true,"disk_bytes":10485760}' WHERE container_name='filler'`)
	r.box.up["filler"] = false
	r.look(t, 6)
	if r.box.stops["other"] != 0 {
		t.Fatalf("the second, innocent run was ended: %v", r.box.stops)
	}
}

func TestAnImageVolumeCountsAgainAfterAStop(t *testing.T) {
	r := newRig(t)
	put(t, filepath.Join(r.dir, "filler", "work", "f"), 10<<10)
	put(t, filepath.Join(r.dir, "vol", "f"), 8<<10)
	r.box.vol["other"] = filepath.Join(r.dir, "vol")
	r.look(t, 6)
	if r.box.stops["other"] != 0 {
		t.Fatalf("the run with an image volume was ended for what it wrote before the stop: %v", r.box.stops)
	}
}

func TestAStopThatFailedIsTriedAgainBelowTheLine(t *testing.T) {
	r := newRig(t)
	put(t, filepath.Join(r.dir, "filler", "work", "f"), 10<<10)
	r.box.stopFails = 1
	r.look(t, 1)
	r.d = Disk{Percent: 89, Used: 89 << 20, Free: 11 << 20}
	r.look(t, 5)
	if r.box.up["filler"] {
		t.Fatalf("the run has its reason, its alert says Paranoia ended it, and it still runs: %v", r.box.stops)
	}
}

func TestThePartsLeaveOverlaysOwnFolderAlone(t *testing.T) {
	dir := t.TempDir()
	w := filepath.Join(dir, "ws-1-2", "layers", "7", "0", "work", "work")
	if err := os.MkdirAll(w, 0o755); err != nil {
		t.Fatal(err)
	}
	os.Chmod(w, 0)
	RunDirParts(dir, "buildcache", nil)(context.Background())
	if fi, _ := os.Lstat(w); fi.Mode().Perm() != 0 {
		t.Fatalf("overlay's work folder is now %v", fi.Mode())
	}
}

func TestTheGuardLooksWhileThePartsAreMeasured(t *testing.T) {
	r := newRig(t)
	r.g.Parts = func(context.Context) []Part { time.Sleep(4 * time.Second); return nil }
	at := time.Now()
	r.look(t, 1)
	defer r.g.tells.Wait()
	if d := time.Since(at); d > 2*time.Second {
		t.Fatalf("one look took %s while the parts were measured (the walk may take %s)", d, measureTime)
	}
}
