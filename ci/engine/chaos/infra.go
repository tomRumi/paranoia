package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

// eventLog counts container START events by name, from `podman events`: the world's own record of how often a container really ran. A name started twice is a double start,
// whatever the engine says about it. (Create events are not counted: a container that was created and never started, the case of a slow `podman run`, is replaced by design.)
type eventLog struct {
	mu     sync.Mutex
	creats map[string]int
	e      *Env
}

func startEvents(ctx context.Context, e *Env) *eventLog {
	l := &eventLog{creats: map[string]int{}, e: e}
	go func() {
		for ctx.Err() == nil {
			// The watcher runs under timeout(1), set to the end of the soak plus its drain: a chaos process that is killed instead of cancelled leaves nothing behind for ever
			// (it did: six `podman events`, reparented to init, for 9 to 13 hours; `podman events --until` does not end a stream that has no event). A cancel sends TERM to timeout,
			// which passes it on; killing timeout itself would orphan podman.
			left := time.Until(e.Start.Add(e.Dur + 15*time.Minute))
			if left < time.Minute {
				return
			}
			cmd := exec.CommandContext(ctx, "timeout", strconv.Itoa(int(left.Seconds())), e.Podman, "events", "--filter", "label=ao.instance="+e.Inst, "--filter", "event=start", "--format", "json")
			cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
			out, err := cmd.StdoutPipe()
			if err != nil || cmd.Start() != nil {
				time.Sleep(2 * time.Second)
				continue
			}
			sc := bufio.NewScanner(out)
			sc.Buffer(make([]byte, 1<<20), 1<<20)
			for sc.Scan() {
				var ev struct{ Name, Status, Type string }
				if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Name != "" {
					l.mu.Lock()
					l.creats[ev.Name]++
					l.mu.Unlock()
				}
			}
			cmd.Wait()
			time.Sleep(time.Second)
		}
	}()
	return l
}

func (l *eventLog) doubles() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := map[string]int{}
	for k, v := range l.creats {
		if v > 1 {
			out[k] = v
		}
	}
	return out
}

// pgOK: a fresh connection, not the pool's.
func (e *Env) pgOK() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, e.DSN)
	if err != nil {
		return false
	}
	defer c.Close(context.Background())
	var one int
	return c.QueryRow(ctx, `SELECT 1`).Scan(&one) == nil
}

// watchPG notes when Postgres is unreachable: an impairment for the stall clock, and the observed effect of P-kill and P-restart.
func (e *Env) watchPG(ctx context.Context) {
	down := false
	imp := -1
	for ctx.Err() == nil {
		ok := e.pgOK()
		if !ok && !down {
			down = true
			imp = e.beginImpair("pg-down")
			e.logf("postgres unreachable")
			e.pgFaultSeen()
		}
		if ok && down {
			down = false
			e.endImpair(imp)
			e.logf("postgres reachable again")
		}
		time.Sleep(time.Second)
	}
}

var pgFault struct {
	sync.Mutex
	name string
}

func (e *Env) setPGFault(n string) { pgFault.Lock(); pgFault.name = n; pgFault.Unlock() }
func (e *Env) pgFaultSeen() {
	pgFault.Lock()
	n := pgFault.name
	pgFault.name = ""
	pgFault.Unlock()
	if n != "" {
		e.observe(n)
	}
}

// watchEngines: no engine alive is an impairment.
func (e *Env) watchEngines(ctx context.Context) {
	none := false
	imp := -1
	for ctx.Err() == nil {
		n := len(e.liveEngines())
		if n == 0 && !none {
			none = true
			imp = e.beginImpair("no-engine")
		}
		if n > 0 && none {
			none = false
			e.endImpair(imp)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// markers reads the fault markers the fake harness wrote into the run directories (the proof that the harness really did it) and counts them. It also removes the run
// directories of runs that ended more than five minutes ago, so that the disk stays bounded (a 12 MB result per `big` run adds up over four hours).
func (e *Env) markers(ctx context.Context) {
	seen := map[string]bool{}
	pending := map[string]string{} // marker file -> the fault's name: fired (the harness did it), not yet observed (the engine has dealt with the run it was done to)
	for ctx.Err() == nil {
		ms, _ := filepath.Glob(filepath.Join(e.RunDir, "ao-*", "outbox", "fault.txt"))
		for _, m := range ms {
			if seen[m] {
				continue
			}
			seen[m] = true
			b, err := os.ReadFile(m)
			if err != nil {
				continue
			}
			name := "H-" + strings.TrimSpace(string(b))
			e.fire(name)
			pending[m] = name
		}
		for m, name := range pending { // observed: the run the harness misbehaved in has ended, whichever way the engine took it (a marker only proves the harness did it)
			var st string
			container := filepath.Base(filepath.Dir(filepath.Dir(m)))
			if e.pgOK() && e.Pool.QueryRow(ctx, `SELECT status FROM ao.runs WHERE container_name=$1`, container).Scan(&st) == nil && st != "starting" && st != "running" {
				e.observe(name)
				delete(pending, m)
			}
		}
		if e.pgOK() {
			rows, err := e.Pool.Query(ctx, `SELECT container_name FROM ao.runs WHERE status NOT IN ('starting','running') AND ended_at < now() - interval '5 minutes'`)
			if err == nil {
				var names []string
				for rows.Next() {
					var n string
					rows.Scan(&n)
					names = append(names, n)
				}
				rows.Close()
				for _, n := range names {
					p := filepath.Join(e.RunDir, n)
					if _, err := os.Stat(p); err == nil {
						os.RemoveAll(p)
						for k := range seen {
							if strings.HasPrefix(k, p+"/") {
								delete(seen, k)
							}
						}
					}
				}
			}
		}
		time.Sleep(10 * time.Second)
	}
}

// ctl writes or removes a fault knob (a file the engines read at every use).
func (e *Env) ctl(name, val string) {
	p := filepath.Join(e.RunDir, "ctl", name)
	if val == "" {
		os.Remove(p)
		return
	}
	os.WriteFile(p, []byte(val), 0o666)
}

func (e *Env) pod(args ...string) (string, error) {
	out, err := exec.Command(e.Podman, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// runContainers lists the names of the containers of the live runs, from podman.
func (e *Env) runContainers() map[string]string {
	out, err := e.pod("ps", "-a", "--filter", "label=ao.instance="+e.Inst, "--format", "{{.Names}} {{.State}}")
	m := map[string]string{}
	if err != nil {
		return nil
	}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) == 2 {
			m[f[0]] = f[1]
		}
	}
	return m
}

// quiesce ends the faults and lets the owner finish what is in flight, so that the final checks look at a system that has had the chance to settle.
func (e *Env) quiesce(ctx context.Context) {
	for _, k := range []string{"harness-fault-pct", "created-pct", "start-fail-pct", "die-permille", "slow-permille", "connector-mode", "verdict-bug-pct", "ask-pct", "resume-wait-pct"} {
		e.ctl(k, "")
	}
	e.Pool.Exec(ctx, `UPDATE ao.settings SET value='false' WHERE key='paused'`)
	e.Pool.Exec(ctx, `ALTER DATABASE chaos RESET statement_timeout`)
	for i := 0; i < 60 && !e.pgOK(); i++ {
		e.pod("start", e.PG)
		time.Sleep(time.Second)
	}
	for _, g := range e.Engines {
		g.mu.Lock()
		up := g.up
		g.mu.Unlock()
		if !up {
			e.startEngine(ctx, g)
		}
	}
	e.logf("drain: no more faults; the owner finishes what is in flight")
	end := time.Now().Add(6 * time.Minute)
	for time.Now().Before(end) && ctx.Err() == nil {
		e.drainOnce(ctx)
		time.Sleep(1500 * time.Millisecond)
		if e.settled(ctx) {
			break
		}
	}
}

// settled: every card is at rest. A card that waits for a WIP place while the project's WIP is full and every holder waits for a PERSON (a Blocked card keeps its place on purpose,
// design 4.7; a gate waits for the owner) is waiting on a person too: that is a stable place, visibly so (the holder's chip says it).
func (e *Env) settled(ctx context.Context) bool {
	var n, waiters, active int
	if err := e.Pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state NOT IN ('idle','done','blocked','waiting_wip')),
		count(*) FILTER (WHERE state='waiting_wip'),
		count(*) FILTER (WHERE wip_held AND state NOT IN ('blocked','waiting_gate')) FROM ao.cards`).Scan(&n, &waiters, &active); err != nil {
		return false
	}
	return n == 0 && (waiters == 0 || active == 0)
}
