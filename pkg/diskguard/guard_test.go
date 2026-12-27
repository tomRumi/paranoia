package diskguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

func TestOnlyARunThatWroteAsMuchAsIsStillFreeIsEnded(t *testing.T) {
	for _, c := range []struct {
		name   string
		atLine bool
		runs   []Load
		want   int64
	}{
		{"exactly what is free", true, []Load{{ID: 1, Written: 40}, {ID: 2, Written: 100}}, 2},
		{"one byte below", true, []Load{{ID: 1, Written: 99}}, 0},
		{"below the line", false, []Load{{ID: 1, Written: 500}}, 0},
		{"one is still being ended", true, []Load{{ID: 1, Written: 500}, {ID: 2, Stopping: true}}, 0},
		{"none wrote", true, []Load{{ID: 1}}, 0},
	} {
		if id, ok := Decide(100, c.atLine, c.runs); ok != (c.want != 0) || ok && id != c.want {
			t.Errorf("%s: %d %v", c.name, id, ok)
		}
	}
}

func put(t *testing.T, path string, kb int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", kb<<10)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func size(t *testing.T, runDir, dir string) int64 {
	t.Helper()
	w, err := newWalker(runDir)
	if err != nil {
		t.Fatal(err)
	}
	n, err := w.tree(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A hard link counts once, a folder the agent closed is still counted, and a link out of the folder is not followed.
func TestTheCountOfAFolder(t *testing.T) {
	run := t.TempDir()
	put(t, filepath.Join(run, "out", "big"), 4096)
	put(t, filepath.Join(run, "ws", "one"), 1024)
	put(t, filepath.Join(run, "ws", "hidden", "two"), 1024)
	if err := os.Link(filepath.Join(run, "ws", "one"), filepath.Join(run, "ws", "again")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(run, "out"), filepath.Join(run, "ws", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(run, "ws", "hidden"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(run, "ws", "hidden"), 0o755) })
	if n := size(t, run, filepath.Join(run, "ws")); n < 2<<20 || n >= 3<<20 {
		t.Fatalf("%d bytes", n)
	}
}

func start(t *testing.T, run, name string) {
	t.Helper()
	if err := Start(context.Background(), run, name, []Folder{{Path: filepath.Join(run, name, "work"), Name: "/work"}}); err != nil {
		t.Fatal(err)
	}
}

// The count is from the run's own start: a second record changes nothing. After a stop the others are counted again from there.
func TestTheStartOfTheCount(t *testing.T) {
	run := t.TempDir()
	put(t, filepath.Join(run, "a", "work", "old"), 1024)
	start(t, run, "a")
	first, _ := read(run, "a")
	put(t, filepath.Join(run, "a", "work", "new"), 1024)
	start(t, run, "a")
	if again, _ := read(run, "a"); again.Folders[0].Size != first.Folders[0].Size || first.Folders[0].Size < 1<<20 {
		t.Fatalf("%+v %+v", first, again)
	}
	g := &Guard{RunDir: run, Box: &stubborn{}, stops: map[int64]*stop{}}
	if err := g.recount(context.Background(), 2, []*liveRun{{id: 1, name: "a"}}); err != nil {
		t.Fatal(err)
	}
	if now, _ := read(run, "a"); now.Folders[0].Size <= first.Folders[0].Size {
		t.Fatalf("not counted again: %+v", now)
	}
}

func TestTheVolumesAndTheLogOfAContainer(t *testing.T) {
	volumes, log, err := parseWritable(`WARN something
{"Mounts":[{"Type":"bind","Source":"/r/ws/work","Destination":"/work"},{"Type":"volume","Name":"s","Source":"/v/s","Destination":"/state"},{"Type":"volume","Name":"x","Source":"/v/x","Destination":"/data"}],"HostConfig":{"LogConfig":{"Path":"/c/ctr.log"}}}`)
	if err != nil || log != "/c/ctr.log" || len(volumes) != 1 || volumes[0] != (Folder{Path: "/v/x", Name: "the volume at /data"}) {
		t.Fatalf("%+v %q %v", volumes, log, err)
	}
}

type stubborn struct{ stops, kills int }

func (*stubborn) Inspect(context.Context, string) (contract.ContainerState, error) {
	return contract.ContainerState{Exists: true, Status: "running"}, nil
}
func (s *stubborn) Stop(context.Context, string, time.Duration) error {
	s.stops++
	return errors.New("podman does not answer")
}
func (s *stubborn) Kill(context.Context, string) error { s.kills++; return errors.New("nor now") }
func (*stubborn) Writable(context.Context, string) ([]Folder, string, error) {
	return nil, "", nil
}

// A container that no stop ends is killed, then named in its alert, and the guard goes on. The disk alert that was already open says what takes the space while the disk is at
// the line, and has its plain words again below it.
func TestAStopThatNeverTakesAndTheWordsOfTheDiskAlert(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','system') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	text := func(key string) (s string) {
		if err := pool.QueryRow(ctx, `SELECT text FROM ao.alerts WHERE key=$1 AND resolved_at IS NULL`, key).Scan(&s); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		return s
	}
	box := &stubborn{}
	g := &Guard{DB: pool, Box: box, RunDir: t.TempDir(), stops: map[int64]*stop{}}
	alerts := ops.Store{DB: pool}
	if err := alerts.Raise(ctx, 0, alertKey(7), "filled", "readiness"); err != nil {
		t.Fatal(err)
	}
	s := &stop{run: liveRun{id: 7, kind: "chat"}}
	for range giveUpAfter {
		g.end(ctx, s)
	}
	if !s.stuck || box.stops != killAfter || box.kills != giveUpAfter-killAfter {
		t.Fatalf("%+v %+v", s, box)
	}
	if got := text(alertKey(7)); !strings.Contains(got, "R-7 filled the disk and cannot be stopped") {
		t.Fatal(got)
	}

	if err := alerts.Raise(ctx, 0, "ready.disk", "The disk is 81% full. New runs are refused at 90%.", "readiness"); err != nil {
		t.Fatal(err)
	}
	percent := 92
	g = &Guard{DB: pool, Box: box, RunDir: g.RunDir, Line: func(context.Context) int { return 90 },
		Disk: func() (Disk, error) { return Disk{Percent: percent, Used: 30 << 30, Free: 2 << 30}, nil },
		Parts: func(context.Context) []Part {
			return []Part{{"trash", 1 << 30}, {"build caches", 20 << 30}, {"research volumes", 0}}
		}}
	look := func() {
		t.Helper()
		if err := g.Look(ctx); err != nil {
			t.Fatal(err)
		}
		g.tells.Wait()
	}
	look()
	// the alert of the stuck run is open: the words allow for a run that was ended
	if got, want := text("ready.disk"), "Largest: build caches 20.0 GB, trash 1.0 GB. 9.0 GB is not explained by these."; !strings.Contains(got, want) || !strings.Contains(got, "No other running run wrote as much as is still free.") {
		t.Fatal(got)
	}
	if err := alerts.Resolve(ctx, alertKey(7)); err != nil {
		t.Fatal(err)
	}
	g.partAt = time.Time{}
	look()
	if got := text("ready.disk"); !strings.Contains(got, "No running run wrote as much as is still free, so none was ended.") {
		t.Fatal(got)
	}
	percent = 80
	look()
	if got := text("ready.disk"); got != "The disk is 80% full. New runs are refused at 90%." {
		t.Fatal(got)
	}
}
