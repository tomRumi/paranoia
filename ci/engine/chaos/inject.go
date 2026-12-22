package main

import (
	"bufio"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// The injector. Every fault of ci/engine/FAULTS.md is a function that fires it and then PROVES its effect with a probe that does not trust the injector: the container
// really exited with that code, a backend really waits for a lock. Count.Fired says how often it was tried, Count.Observed how often it did something.

type fault struct {
	name  string
	every time.Duration // the base interval of the 4 h schedule (at least 40 attempts, so that 20 observed effects are reachable)
	fn    func(e *Env, ctx context.Context)
}

func (e *Env) faults() []fault {
	m := time.Minute
	return []fault{
		{"C-kill", 100 * time.Second, (*Env).cKill},
		{"C-stop", 3 * m, (*Env).cStop},
		{"C-rm", 3 * m, (*Env).cRm},
		{"C-created", 5 * m, (*Env).cCreated},
		{"C-nostart", 5 * m, (*Env).cNoStart},
		{"E-kill9", 3 * m, (*Env).eKill9},
		{"E-term", 5 * m, (*Env).eTerm},
		{"E-die", 5 * m, (*Env).eDie},
		{"E-allkill", 8 * m, (*Env).eAllKill},
		{"P-kill", 8 * m, (*Env).pKill},
		{"P-restart", 5 * m, (*Env).pRestart},
		{"P-lock-table", 5 * m, (*Env).pLockTable},
		{"P-lock-row", 4 * m, (*Env).pLockRow},
		{"P-conns", 8 * m, (*Env).pConns},
		{"P-stmt-timeout", 4 * m, (*Env).pStmtTimeout},
		{"P-slow-settings", 6 * m, (*Env).pSlowSettings},
		{"P-notify-lost", 5 * m, (*Env).pNotifyLost},
		{"U-pause", 6 * m, (*Env).uPause},
	}
}

// inject runs the schedule. scale makes it denser (a short run); harness faults are a standing share of the runs.
func (e *Env) inject(ctx context.Context, scale float64) {
	e.ctl("harness-fault-pct", "12")
	e.ctl("verdict-bug-pct", "10")
	e.ctl("ask-pct", "8")          // H-ask: a share of the runs end by asking the owner a question (ask_owner, design 5.5): the card parks, the owner answers, the card resumes
	e.ctl("resume-wait-pct", "30") // a run woken by an answer meets a busy provider for this share: park, answer, provider wait, resume
	var wg sync.WaitGroup
	for _, f := range e.faults() {
		f := f
		every := time.Duration(float64(f.every) / scale)
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.NewTimer(time.Duration(rand.Int64N(int64(every))) + 20*time.Second)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
				if e.stop.Load() {
					return
				}
				if e.pgOK() || strings.HasPrefix(f.name, "P-") {
					e.fire(f.name)
					f.fn(e, ctx)
				}
				t.Reset(every/2 + time.Duration(rand.Int64N(int64(every))))
			}
		}()
	}
	wg.Add(1)
	go func() { defer wg.Done(); e.connWindows(ctx, scale) }()
	wg.Wait()
}

// ---- containers ---------------------------------------------------------------------------------------------------

// liveContainers: containers of runs the database says are running AND podman says run.
func (e *Env) liveContainers(ctx context.Context) []string {
	rows, err := e.Pool.Query(ctx, `SELECT container_name FROM ao.runs WHERE status='running'`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	have := e.runContainers()
	var out []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		if have[n] == "running" {
			out = append(out, n)
		}
	}
	return out
}

func (e *Env) inspectExit(n string) (string, string) {
	out, err := e.pod("inspect", n, "--format", "{{.State.Status}} {{.State.ExitCode}}")
	if err != nil {
		return "gone", ""
	}
	f := strings.Fields(out)
	if len(f) != 2 {
		return out, ""
	}
	return f[0], f[1]
}

func (e *Env) cKill(ctx context.Context) {
	l := e.liveContainers(ctx)
	if len(l) == 0 {
		return
	}
	n := l[rand.IntN(len(l))]
	e.pod("kill", n)
	if e.sawExit(ctx, n, "137") {
		e.observe("C-kill")
	}
}

// sawExit proves that the container really ended with this code: seen exited with it, or, when the engine already collected and removed it, recorded in the run row.
func (e *Env) sawExit(ctx context.Context, n string, codes ...string) bool {
	for i := 0; i < 40; i++ {
		st, code := e.inspectExit(n)
		if st == "exited" {
			for _, c := range codes {
				if code == c {
					return true
				}
			}
		}
		if st == "gone" {
			var x *int
			e.Pool.QueryRow(ctx, `SELECT exit_code FROM ao.runs WHERE container_name=$1`, n).Scan(&x)
			if x != nil {
				for _, c := range codes {
					if fmt.Sprint(*x) == c {
						return true
					}
				}
			}
			if i > 15 {
				return false
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func (e *Env) cStop(ctx context.Context) {
	l := e.liveContainers(ctx)
	if len(l) == 0 {
		return
	}
	n := l[rand.IntN(len(l))]
	e.pod("stop", "-t", "1", n)
	if e.sawExit(ctx, n, "143", "137") {
		e.observe("C-stop")
	}
}

func (e *Env) cRm(ctx context.Context) {
	l := e.liveContainers(ctx)
	if len(l) == 0 {
		return
	}
	n := l[rand.IntN(len(l))]
	var st string
	e.Pool.QueryRow(ctx, `SELECT status FROM ao.runs WHERE container_name=$1`, n).Scan(&st)
	e.pod("rm", "-f", "-v", "-t", "0", n)
	if _, gone := e.inspectExit(n); gone == "" && st == "running" {
		e.observe("C-rm")
	}
}

func (e *Env) lines(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		n++
	}
	return n
}

func (e *Env) cCreated(ctx context.Context) {
	p := filepath.Join(e.RunDir, "decoys.log")
	before := e.lines(p)
	e.ctl("created-pct", "70")
	time.Sleep(25 * time.Second)
	e.ctl("created-pct", "")
	for i := before; i < e.lines(p); i++ {
		e.observe("C-created")
	}
}

func (e *Env) cNoStart(ctx context.Context) {
	var before int
	e.Pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE summary LIKE '%injected: podman run could not start%'`).Scan(&before)
	e.ctl("start-fail-pct", "60")
	time.Sleep(20 * time.Second)
	e.ctl("start-fail-pct", "")
	time.Sleep(2 * time.Second)
	var after int
	if e.Pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE summary LIKE '%injected: podman run could not start%'`).Scan(&after) == nil {
		for i := before; i < after; i++ {
			e.observe("C-nostart")
		}
	}
}

// ---- engines ------------------------------------------------------------------------------------------------------

func (e *Env) pickEngine() *Engine {
	l := e.liveEngines()
	if len(l) == 0 {
		return nil
	}
	return l[rand.IntN(len(l))]
}

func (e *Env) waitDown(g *Engine, d time.Duration) bool {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		g.mu.Lock()
		up := g.up
		g.mu.Unlock()
		if !up {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func (e *Env) eKill9(ctx context.Context) {
	g := e.pickEngine()
	if g == nil {
		return
	}
	syscall.Kill(-g.pid, syscall.SIGKILL)
	if e.waitDown(g, 5*time.Second) {
		e.observe("E-kill9")
	}
}

func (e *Env) eTerm(ctx context.Context) {
	g := e.pickEngine()
	if g == nil {
		return
	}
	syscall.Kill(-g.pid, syscall.SIGTERM)
	if e.waitDown(g, 15*time.Second) {
		e.observe("E-term")
	}
}

func (e *Env) eDie(ctx context.Context) {
	e.ctl("die-permille", "40")
	time.Sleep(20 * time.Second)
	e.ctl("die-permille", "")
}

func (e *Env) eAllKill(ctx context.Context) {
	var gs []*Engine
	for _, g := range e.liveEngines() {
		gs = append(gs, g)
		syscall.Kill(-g.pid, syscall.SIGKILL)
	}
	n := 0
	for _, g := range gs {
		if e.waitDown(g, 5*time.Second) {
			n++
		}
	}
	if len(gs) == len(e.Engines) && n == len(gs) {
		e.observe("E-allkill")
	}
}

// ---- postgres -----------------------------------------------------------------------------------------------------

// postmasterStart is when the Postgres under test started (zero when it cannot be asked). A restart or a kill that happened changes it, whatever the watcher's one-second sampling saw.
func (e *Env) postmasterStart(ctx context.Context) time.Time {
	var t time.Time
	for i := 0; i < 20; i++ {
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := e.Pool.QueryRow(c, `SELECT pg_postmaster_start_time()`).Scan(&t)
		cancel()
		if err == nil {
			return t
		}
		time.Sleep(500 * time.Millisecond)
	}
	return time.Time{}
}

// pgFaultProved: the fault is OBSERVED when the postmaster started again, even if the watcher, which samples once a second, never caught the server down (a fast restart fell between two
// samples: 4 of 12 restarts were counted in a one-hour soak). The observation is the effect itself, not the sampling; the watcher may already have counted it (pgFaultSeen counts once).
func (e *Env) pgFaultProved(ctx context.Context, before time.Time) {
	if before.IsZero() {
		return
	}
	if after := e.postmasterStart(ctx); after.After(before) {
		e.pgFaultSeen()
	}
}

func (e *Env) pKill(ctx context.Context) {
	before := e.postmasterStart(ctx)
	e.setPGFault("P-kill")
	e.pod("kill", e.PG)
	time.Sleep(time.Duration(3+rand.IntN(4)) * time.Second)
	for i := 0; i < 30 && !e.pgOK(); i++ {
		e.pod("start", e.PG)
		time.Sleep(time.Second)
	}
	e.pgFaultProved(ctx, before)
	e.setPGFault("")
}

func (e *Env) pRestart(ctx context.Context) {
	before := e.postmasterStart(ctx)
	e.setPGFault("P-restart")
	e.pod("restart", "-t", "1", e.PG)
	for i := 0; i < 30 && !e.pgOK(); i++ {
		time.Sleep(time.Second)
	}
	e.pgFaultProved(ctx, before)
	e.setPGFault("")
}

// waiters counts the backends that wait for the lock the backend `holder` holds, from a separate connection: the proof that the lock really delays somebody.
func (e *Env) waiters(ctx context.Context, holder int) int {
	c, err := pgx.Connect(ctx, e.DSN)
	if err != nil {
		return 0
	}
	defer c.Close(ctx)
	var n int
	c.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))`, holder).Scan(&n)
	return n
}

func (e *Env) holdLock(ctx context.Context, name, sql string, d time.Duration) {
	c, err := pgx.Connect(ctx, e.DSN)
	if err != nil {
		return
	}
	defer c.Close(context.Background())
	imp := e.beginImpair(name)
	defer e.endImpair(imp)
	tx, err := c.Begin(ctx)
	if err != nil {
		return
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, sql); err != nil {
		return
	}
	var pid int
	c.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid)
	seen := false
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		time.Sleep(time.Second)
		if e.waiters(ctx, pid) > 0 {
			seen = true
		}
	}
	if seen {
		e.observe(name)
	}
}

func (e *Env) pLockTable(ctx context.Context) {
	e.holdLock(ctx, "P-lock-table", `LOCK TABLE ao.cards IN SHARE ROW EXCLUSIVE MODE`, 20*time.Second)
}

func (e *Env) pLockRow(ctx context.Context) {
	var id int64
	if e.Pool.QueryRow(ctx, `SELECT id FROM ao.cards WHERE state IN ('running','ready','starting','waiting_gate','waiting_wip') ORDER BY random() LIMIT 1`).Scan(&id) != nil {
		return
	}
	e.holdLock(ctx, "P-lock-row", fmt.Sprintf(`SELECT id FROM ao.cards WHERE id=%d FOR UPDATE`, id), 25*time.Second)
}

func (e *Env) pSlowSettings(ctx context.Context) {
	e.holdLock(ctx, "P-slow-settings", `LOCK TABLE ao.settings IN ACCESS EXCLUSIVE MODE`, 20*time.Second)
}

func (e *Env) pConns(ctx context.Context) {
	c, err := pgx.Connect(ctx, e.DSN)
	if err != nil {
		return
	}
	defer c.Close(context.Background())
	var max, reserved int
	c.QueryRow(ctx, `SELECT current_setting('max_connections')::int, current_setting('superuser_reserved_connections')::int`).Scan(&max, &reserved)
	imp := e.beginImpair("P-conns")
	defer e.endImpair(imp)
	var held []*pgx.Conn
	defer func() {
		for _, h := range held {
			h.Close(context.Background())
		}
	}()
	for i := 0; i < max+5; i++ {
		h, err := pgx.Connect(ctx, e.DSN)
		if err != nil {
			if strings.Contains(err.Error(), "too many clients") || strings.Contains(err.Error(), "remaining connection slots") {
				e.observe("P-conns") // the probe's own connection was refused: the server really is out of connections
			}
			break
		}
		held = append(held, h)
	}
	time.Sleep(12 * time.Second)
}

func (e *Env) pStmtTimeout(ctx context.Context) {
	imp := e.beginImpair("P-stmt-timeout")
	defer e.endImpair(imp)
	logs := func() int {
		out, _ := e.pod("logs", e.PG)
		return strings.Count(out, "canceling statement due to statement timeout")
	}
	before := logs()
	e.Pool.Exec(ctx, `ALTER DATABASE chaos SET statement_timeout='120ms'`)
	e.Pool.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname='chaos' AND pid <> pg_backend_pid()`) // so that the engines reconnect under it
	time.Sleep(35 * time.Second)
	e.Pool.Exec(ctx, `ALTER DATABASE chaos RESET statement_timeout`)
	e.Pool.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname='chaos' AND pid <> pg_backend_pid()`)
	if logs() > before {
		e.observe("P-stmt-timeout")
	}
}

func (e *Env) pNotifyLost(ctx context.Context) {
	gone := 0
	for i := 0; i < 8; i++ {
		rows, err := e.Pool.Query(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname='chaos' AND query LIKE 'LISTEN ao%' AND pid <> pg_backend_pid()`)
		if err == nil {
			for rows.Next() {
				var ok bool
				rows.Scan(&ok)
				if ok {
					gone++
				}
			}
			rows.Close()
		}
		time.Sleep(2500 * time.Millisecond)
	}
	if gone > 0 {
		e.observe("P-notify-lost")
	}
}

// ---- connector, pause ---------------------------------------------------------------------------------------------

// connWindows: the connector's four faults, one window at a time. They share ONE knob (connector-mode), so the old schedule, four independent timers, wiped each other's windows
// (any window ending cleared the mode of the others) and left the two faults that only a card at the publish step feels (refuse, unknown) with a fraction of their airtime: 8 and
// 11 effects in a 4 h soak against a floor of 20. Now they take turns, and the two that need a card at the publish step get most of the time.
func (e *Env) connWindows(ctx context.Context, scale float64) {
	type win struct {
		name, mode string
		d          time.Duration
	}
	cycle := []win{{"X-conn-refuse", "refuse", 3 * time.Minute}, {"X-conn-unknown", "unknown", 3 * time.Minute}, {"X-conn-err", "err", 60 * time.Second}, {"X-conn-unverified", "unverified", 2 * time.Minute}}
	q := map[string]string{
		"X-conn-err":        `SELECT count(*) FROM ao.history WHERE summary LIKE '%injected: the connector did not answer%'`,
		"X-conn-unverified": `SELECT count(*) FROM ao.effects WHERE kind='restore_point' AND status='failed'`,
		// the history is append-only: an effect row goes back to started on a Re-run and leaves 'failed' or 'unknown', so counting rows in those states lost most of what the fault caused
		"X-conn-refuse":  `SELECT count(*) FROM ao.history WHERE action='card.blocked' AND summary LIKE 'The publish was refused by the connector%'`,
		"X-conn-unknown": `SELECT count(*) FROM ao.history WHERE action='card.blocked' AND summary LIKE 'Whether the publish happened is unknown%'`,
	}
	sleep := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	if !sleep(20 * time.Second) {
		return
	}
	for !e.stop.Load() {
		for _, w := range cycle {
			if e.stop.Load() || !e.pgOK() {
				break
			}
			var before, after int
			e.Pool.QueryRow(ctx, q[w.name]).Scan(&before)
			e.fire(w.name)
			e.ctl("connector-mode", w.mode)
			ok := sleep(max(time.Duration(float64(w.d)/scale), 10*time.Second))
			e.ctl("connector-mode", "")
			if !ok {
				return
			}
			sleep(3 * time.Second)
			if e.Pool.QueryRow(ctx, q[w.name]).Scan(&after) == nil {
				for i := before; i < after; i++ {
					e.observe(w.name)
				}
			}
		}
		if !sleep(time.Duration(float64(90*time.Second) / scale)) {
			return
		}
	}
}

func (e *Env) uPause(ctx context.Context) {
	e.Pool.Exec(ctx, `UPDATE ao.settings SET value='true' WHERE key='paused'`)
	seen := false
	for i := 0; i < 40; i++ { // longer than the 30 s re-check of the cards that wait for a slot, or none of them would meet the switch
		time.Sleep(time.Second)
		var n int
		if e.Pool.QueryRow(ctx, `SELECT count(*) FROM ao.cards WHERE state='waiting_infra'`).Scan(&n) == nil && n > 0 {
			seen = true
		}
	}
	e.Pool.Exec(ctx, `UPDATE ao.settings SET value='false' WHERE key='paused'`)
	if seen {
		e.observe("U-pause")
	}
}
