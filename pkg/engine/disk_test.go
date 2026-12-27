package engine_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/diskguard"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

const mb = 1 << 20

// fakeBox is the guard's view of the fake launcher.
type fakeBox struct {
	*fakes.Launcher
	stopping func(name string)
}

func (b fakeBox) Stop(ctx context.Context, name string, grace time.Duration) error {
	b.stopping(name)
	return b.Launcher.Stop(ctx, name, grace)
}

func (b fakeBox) Kill(_ context.Context, name string) error { b.Launcher.Kill(name); return nil }
func (fakeBox) Writable(context.Context, string) ([]diskguard.Folder, string, error) {
	return nil, "", nil
}

func used(dir string) (n int64) {
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, err := d.Info(); err == nil {
				n += i.Size()
			}
		}
		return nil
	})
	return n
}

// PAR-30: of three running cards one writes without end. It alone is ended, with the disk as its reason although its result was handed in; its card is Blocked and not retried, its
// files and committed work are kept, one alert names it; a run that holds much from before its start is not ended.
func TestTheRunThatFillsTheDiskIsEndedAndTheOthersGoOn(t *testing.T) {
	disk := t.TempDir()
	var mu sync.Mutex
	var takenBack []string
	r := newRig(t, engine.Config{})
	if _, err := r.pool.Exec(r.ctx, `UPDATE ao.projects SET max_agents=5, wip_limit=5; UPDATE ao.settings SET value='5' WHERE key='max_agents_global'`); err != nil {
		t.Fatal(err)
	}
	r.fl.WorkBackHook = func(_ context.Context, name string) error {
		mu.Lock()
		defer mu.Unlock()
		takenBack = append(takenBack, name)
		return nil
	}
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: time.Hour, Result: `{"verdict":"pass","summary":"handed in"}`, HandedIn: true}
	}
	names := map[int64]string{}
	r.fl.StartHook = func(ctx context.Context, s contract.WakeSpec) error {
		ws := filepath.Join(disk, s.Name, "ws")
		if err := os.MkdirAll(ws, 0o755); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		var card int64
		if err := r.pool.QueryRow(ctx, `SELECT card_id FROM ao.runs WHERE container_name=$1`, s.Name).Scan(&card); err != nil {
			return err
		}
		names[card] = s.Name
		if len(names) == 2 { // the second run starts in a workspace that is already large
			if err := os.WriteFile(filepath.Join(ws, "old"), make([]byte, 40*mb), 0o644); err != nil {
				return err
			}
		}
		return diskguard.Start(ctx, disk, s.Name, []diskguard.Folder{{Path: ws, Name: "/work"}})
	}
	var cards []int64
	for i, title := range []string{"filler", "old workspace", "quiet"} {
		id := r.card("demo", title)
		cards = append(cards, id)
		if err := r.move(id, "build"); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(15 * time.Second)
		for r.count(`SELECT count(*) FROM ao.runs WHERE status='running'`) != i+1 {
			if time.Now().After(deadline) {
				t.Fatalf("run %d did not start: %+v", i, r.view(id))
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	filler, old, quiet := names[cards[0]], names[cards[1]], names[cards[2]]

	const size = 100 * mb
	g := &diskguard.Guard{DB: r.pool, Box: fakeBox{r.fl, func(name string) { // the reason is stored before the container is stopped
		if r.count(`SELECT count(*) FROM ao.runs WHERE container_name=$1 AND limit_hit->>'disk'='true'`, name) != 1 {
			t.Errorf("%s was stopped before its reason was stored", name)
		}
	}}, RunDir: disk, Line: func(context.Context) int { return 80 },
		Disk: func() (diskguard.Disk, error) {
			u := used(disk)
			return diskguard.Disk{Percent: int(100 * u / size), Used: u, Free: size - u}, nil
		}}
	gctx, cancel := context.WithCancel(r.ctx)
	var wg sync.WaitGroup
	var atLine atomic.Int64
	wg.Add(2)
	go func() { defer wg.Done(); g.Run(gctx) }()
	go func() { // the filler: 1 MB every 20 ms while its container runs
		defer wg.Done()
		f, err := os.Create(filepath.Join(disk, filler, "ws", "endless"))
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		for gctx.Err() == nil && used(disk) < size {
			if st, _ := r.fl.Inspect(gctx, filler); st.Status != "running" {
				return
			}
			f.Write(make([]byte, mb))
			if atLine.Load() == 0 && used(disk) >= size*80/100 {
				atLine.Store(time.Now().UnixNano())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	defer func() { cancel(); wg.Wait() }()

	v := r.waitState(cards[0], "blocked", 20*time.Second)
	took := time.Since(time.Unix(0, atLine.Load()))
	t.Logf("from the disk line to the Blocked card: %s", took)
	if atLine.Load() == 0 || took > 10*time.Second {
		t.Fatalf("ended %s after the line", took)
	}
	if v.Tag != "INFRA" || !strings.Contains(v.Detail, "filled the disk: it wrote") || !strings.Contains(v.Detail, "/work") {
		t.Fatalf("%+v", v)
	}
	var status, reason string
	if err := r.pool.QueryRow(r.ctx, `SELECT status, reason FROM ao.runs WHERE container_name=$1`, filler).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || !strings.HasPrefix(reason, "This run filled the disk") {
		t.Fatalf("%s %q", status, reason)
	}
	time.Sleep(5 * time.Second) // more looks of the guard and of the engine: no retry, nobody else is ended
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, cards[0]); n != 1 {
		t.Fatalf("retried: %d runs", n)
	}
	for _, name := range []string{old, quiet} {
		if st, _ := r.fl.Inspect(r.ctx, name); st.Status != "running" {
			t.Fatalf("%s was ended too", name)
		}
	}
	for path, least := range map[string]int64{filepath.Join(disk, filler, "ws", "endless"): 30 * mb, filepath.Join(disk, old, "ws", "old"): 40 * mb} {
		if i, err := os.Stat(path); err != nil || i.Size() < least {
			t.Fatalf("%s was not kept: %v", path, err)
		}
	}
	// the database takes writes, and the other two finish well, the disk still over the line
	r.card("demo", "written while the disk is full")
	if u := used(disk); 100*u/size < 80 {
		t.Fatalf("the disk is below the line: %d MB used", u/mb)
	}
	for _, name := range []string{old, quiet} {
		if !r.fl.Finish(name, fakes.Exit{Result: `{"verdict":"pass","summary":"done"}`}) {
			t.Fatalf("%s was ended too", name)
		}
		deadline := time.Now().Add(15 * time.Second)
		for r.count(`SELECT count(*) FROM ao.runs WHERE container_name=$1 AND status='ok' AND limit_hit IS NULL`, name) != 1 {
			if time.Now().After(deadline) {
				t.Fatalf("%s did not finish well", name)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	mu.Lock()
	back := strings.Join(takenBack, " ")
	mu.Unlock()
	if !strings.HasPrefix(back, filler) {
		t.Fatalf("taken back: %q", back)
	}
	var key, alert string
	if err := r.pool.QueryRow(r.ctx, `SELECT 'R-'||id FROM ao.runs WHERE container_name=$1`, filler).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if err := r.pool.QueryRow(r.ctx, `SELECT text FROM ao.alerts WHERE key LIKE 'disk.run:%'`).Scan(&alert); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(alert, key) || !strings.Contains(alert, "on card DEMO-") || !strings.Contains(alert, "filled the disk: it wrote") {
		t.Fatalf("alert %q", alert)
	}
	if n := r.count(`SELECT count(*) FROM ao.alerts WHERE key LIKE 'disk.run:%'`); n != 1 {
		t.Fatalf("%d alerts", n)
	}
	var full string
	if err := r.pool.QueryRow(r.ctx, `SELECT text FROM ao.alerts WHERE key='ready.disk' AND resolved_at IS NULL`).Scan(&full); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(full, "A run that filled it was ended.") {
		t.Fatalf("disk alert %q", full)
	}
	t.Log(alert)
	t.Log(full)
}
