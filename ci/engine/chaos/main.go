// Command chaos is the supervisor of the chaos soak (EG4, ci/engine/chaos.sh): it runs three engines (ci/engine/engd chaos) on one database, a load generator that clicks
// through the real HTTP handlers as the owner does, an injector with the faults of ci/engine/FAULTS.md, and an external checker that reads only the database, podman and HTTP.
// It counts every fault on its OBSERVED effect and exits non-zero when anything the checker looks for was found or a floor was missed. Test code: the product does not import it.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/ci/engine/invariants"
)

// The design's own numbers, which every bound in the checker is derived from (design 4.1, 4.5, 4.7).
const (
	Safety    = 5 * time.Second  // "loop, every 5 s and on NOTIFY" (4.1)
	TxTimeout = 15 * time.Second // "one transaction, with a timeout (15 s by default)" (4.1, G4)
	Recheck   = 30 * time.Second // waiting_slot and waiting_wip re-check every 30 s (4.7)
	MaxAtt    = 3                // G1
)

// Count is one fault's tally: how many times the injector fired it and how many times its effect was seen.
type Count struct{ Fired, Observed int64 }

// Env is everything the parts share.
type Env struct {
	Dir, RunDir, Inst, Podman, DSN, PG, Bin, Plant string
	Pool                                           *pgxpool.Pool
	NEng                                           int
	BasePort                                       int
	Engines                                        []*Engine
	Start                                          time.Time
	Dur                                            time.Duration
	Seed                                           int64
	Floor                                          int
	CheckEvery                                     time.Duration
	lastMoveCheck                                  time.Time

	mu     sync.Mutex
	counts map[string]*Count
	imp    []impair // known impairments, for the stall clock
	finds  []string // what the checker found
	log    *os.File
	logn   int
	stop   atomic.Bool // injection and load stop (the drain phase)
	posts  atomic.Int64
	flight struct { // cards in flight (placed, not Done), sampled every 4 s after the first two minutes
		sync.Mutex
		n, sum, min int
	}
	client *http.Client
	GS     invariants.Graphs
	events *eventLog
}

type impair struct {
	kind     string
	from, to time.Time // to is zero while it lasts
}

func (e *Env) logf(f string, a ...any) {
	line := fmt.Sprintf("%s ", time.Now().Format("15:04:05.000")) + fmt.Sprintf(f, a...) + "\n"
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.log != nil {
		e.logn++
		if e.logn%2000 == 0 { // rotate: the log stays bounded
			if st, err := e.log.Stat(); err == nil && st.Size() > 32<<20 {
				e.log.Truncate(0)
				e.log.Seek(0, 0)
				e.log.WriteString("(log truncated: it passed 32 MB; the findings are in report.txt)\n")
			}
		}
		e.log.WriteString(line)
	}
}

func (e *Env) fire(name string)    { e.count(name).add(1, 0) }
func (e *Env) observe(name string) { e.count(name).add(0, 1) }

func (c *Count) add(f, o int64) { atomic.AddInt64(&c.Fired, f); atomic.AddInt64(&c.Observed, o) }

func (e *Env) count(name string) *Count {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.counts == nil {
		e.counts = map[string]*Count{}
	}
	c := e.counts[name]
	if c == nil {
		c = &Count{}
		e.counts[name] = c
	}
	return c
}

// find records something wrong. The first lines of the report are these.
func (e *Env) find(kind, f string, a ...any) {
	line := kind + ": " + fmt.Sprintf(f, a...)
	e.mu.Lock()
	n := len(e.finds)
	dup := false
	for _, x := range e.finds {
		if x == line {
			dup = true
		}
	}
	if !dup && n < 500 {
		e.finds = append(e.finds, line)
	}
	e.mu.Unlock()
	if !dup {
		e.logf("FOUND %s", line)
	}
}

// impairment bookkeeping: while one lasts, the stall clock does not run (nothing can progress while Postgres is down or locked or no engine is alive).
func (e *Env) beginImpair(kind string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.imp = append(e.imp, impair{kind: kind, from: time.Now()})
	return len(e.imp) - 1
}
func (e *Env) endImpair(i int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.imp[i].to = time.Now()
}

// graceAfter: after an impairment ends the engine needs one poll to see its cards again (Safety, design 4.1). A lease taken during the impairment is already part of a card's
// due time (the checker uses greatest(due_at, claimed_until)), so nothing more is added: a longer grace made the checker blind (the soak injects a lock or an outage every few
// minutes, and a minute of grace after each left no time in which a stall could be seen).
const graceAfter = Safety

// impaired returns how much of [from, to] was impaired (plus the recovery grace after each impairment).
func (e *Env) impaired(from, to time.Time) time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	var iv [][2]time.Time
	for _, x := range e.imp {
		end := x.to
		if end.IsZero() {
			end = time.Now()
		}
		iv = append(iv, [2]time.Time{x.from, end.Add(graceAfter)})
	}
	sort.Slice(iv, func(i, j int) bool { return iv[i][0].Before(iv[j][0]) })
	var total time.Duration
	var cur [2]time.Time
	flush := func() {
		a, b := cur[0], cur[1]
		if a.Before(from) {
			a = from
		}
		if b.After(to) {
			b = to
		}
		if b.After(a) {
			total += b.Sub(a)
		}
	}
	for i, x := range iv {
		if i == 0 {
			cur = x
			continue
		}
		if !x[0].After(cur[1]) {
			if x[1].After(cur[1]) {
				cur[1] = x[1]
			}
			continue
		}
		flush()
		cur = x
	}
	if len(iv) > 0 {
		flush()
	}
	return total
}

func main() {
	var e Env
	flag.StringVar(&e.Dir, "dir", "", "run directory (logs, report)")
	flag.StringVar(&e.RunDir, "rundir", "", "the engines' run directory")
	flag.StringVar(&e.Inst, "inst", "", "container label ao.instance")
	flag.StringVar(&e.Podman, "podman", "podman", "podman")
	flag.StringVar(&e.DSN, "dsn", "", "database")
	flag.StringVar(&e.PG, "pg", "", "name of the Postgres container")
	flag.StringVar(&e.Bin, "bin", "", "directory with engd")
	flag.StringVar(&e.Plant, "plant", "", "name of the planted defect: switched on in the engines as AO_NAIVE (needs the breakfixture build, chaos.sh does that)")
	flag.IntVar(&e.NEng, "engines", 3, "engines")
	flag.IntVar(&e.BasePort, "port", 18300, "first web port")
	flag.DurationVar(&e.Dur, "dur", 10*time.Minute, "duration")
	flag.Int64Var(&e.Seed, "seed", 1, "seed")
	flag.IntVar(&e.Floor, "floor", 0, "every fault needs this many observed effects (0 = not enforced)")
	flag.DurationVar(&e.CheckEvery, "check", 20*time.Second, "interval of the external checker")
	noFaults := flag.Bool("nofaults", false, "inject nothing but the standing harness faults (the plants test the checks, and a fault every few seconds would hide a stall in impairments)")
	cards := flag.Int("cards", 55, "cards in flight")
	scale := flag.Float64("scale", 1, "fault schedule scale: 1 = the 4 h schedule over -dur; larger = more faults")
	flag.Parse()
	if e.Dir == "" || e.RunDir == "" || e.DSN == "" {
		fmt.Fprintln(os.Stderr, "usage: chaos -dir D -rundir R -inst I -dsn DSN -pg NAME -bin B -dur 4h")
		os.Exit(2)
	}
	os.MkdirAll(e.Dir, 0o755)
	lf, err := os.OpenFile(filepath.Join(e.Dir, "chaos.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	e.log = lf
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	e.Start = time.Now()
	pool, err := pgxpool.New(ctx, e.DSN)
	if err != nil {
		fmt.Fprintln(os.Stderr, "database:", err)
		os.Exit(1)
	}
	e.Pool = pool
	jar, _ := cookiejar.New(nil)
	e.client = &http.Client{Jar: jar, Timeout: 20 * time.Second, Transport: sameOrigin{http.DefaultTransport}}
	e.logf("chaos start: %d engines, %s, seed %d, plant %q, floor %d, %d cards", e.NEng, e.Dur, e.Seed, e.Plant, e.Floor, *cards)

	e.events = startEvents(ctx, &e)
	for i := 0; i < e.NEng; i++ {
		e.Engines = append(e.Engines, &Engine{i: i, port: e.BasePort + i})
		e.startEngine(ctx, e.Engines[i])
	}
	if !e.waitUp(ctx, 90*time.Second) {
		fmt.Fprintln(os.Stderr, "no engine came up")
		e.shutdown()
		os.Exit(1)
	}
	if err := e.login(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "login:", err)
		e.shutdown()
		os.Exit(1)
	}
	var wg sync.WaitGroup
	rctx, rcancel := context.WithCancel(ctx) // the workers; the drain and the final checks run on ctx
	run := func(f func()) { wg.Add(1); go func() { defer wg.Done(); f() }() }
	run(func() { e.watchPG(rctx) })
	run(func() { e.watchEngines(rctx) })
	run(func() { e.markers(rctx) })
	run(func() { e.load(rctx, *cards) })
	run(func() {
		if *noFaults {
			e.ctl("verdict-bug-pct", "10")
			return
		}
		e.inject(rctx, *scale)
	})
	run(func() { e.checker(rctx) })
	select {
	case <-time.After(e.Dur):
	case <-ctx.Done():
	}
	e.logf("duration over: draining")
	e.stop.Store(true)
	e.mu.Lock()
	planted := e.Plant != "" && len(e.finds) > 0
	e.mu.Unlock()
	if !planted { // a planted defect that was already found needs no drain
		e.quiesce(ctx)
	}
	e.finalChecks(ctx)
	e.stopAll()
	rcancel()
	wg.Wait()
	code := e.report()
	e.shutdown()
	os.Exit(code)
}

// ---- engines ----------------------------------------------------------------------------------------------------

// Engine is one engd chaos process the supervisor keeps alive.
type Engine struct {
	i, port  int
	mu       sync.Mutex
	cmd      *exec.Cmd
	up       bool
	stopping bool
	pid      int
	starts   int
	die      int // exits with code 3 (injected death)
	kills    int
	logf     *os.File
}

func (e *Env) engineEnv(g *Engine) []string {
	env := append(os.Environ(), "AO_DSN="+e.DSN, "WEBPORT="+fmt.Sprint(g.port), "RUNDIR="+e.RunDir, "INSTANCE="+e.Inst, "PODMAN="+e.Podman, "TIMEOUT_UNIT=1s", "WORKERS=4")
	if e.Plant != "" { // the planted defect is switched on in the engines (engd is built with -tags breakfixture when a plant is named); before this line nothing did, and every plant "passed"
		env = append(env, "AO_NAIVE="+e.Plant)
	}
	return env
}

func (e *Env) startEngine(ctx context.Context, g *Engine) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopping {
		return
	}
	lp := filepath.Join(e.Dir, fmt.Sprintf("engd-%d.log", g.i))
	if st, err := os.Stat(lp); err == nil && st.Size() > 16<<20 { // rotate: bounded disk
		os.Rename(lp, lp+".1")
	}
	f, err := os.OpenFile(lp, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		e.logf("cannot open %s: %v", lp, err)
		return
	}
	cmd := exec.Command(filepath.Join(e.Bin, "engd"), "chaos")
	cmd.Env = e.engineEnv(g)
	cmd.Stdout, cmd.Stderr = f, f
	// Own process group (the injector signals the group) AND the kernel's death signal: the supervisor is the engines' owner, and when it dies by SIGKILL, a timeout or its unit ending no engine
	// may outlive it (one did, held the web port and the next run's lock, and the next run crash-looped on it: slice-5 review, point iii).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		e.logf("engine %d does not start: %v", g.i, err)
		f.Close()
		return
	}
	g.cmd, g.pid, g.up, g.starts = cmd, cmd.Process.Pid, true, g.starts+1
	g.logf = f
	go func() {
		err := cmd.Wait()
		code := cmd.ProcessState.ExitCode()
		g.mu.Lock()
		g.up = false
		if code == 3 {
			g.die++
		}
		if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			g.kills++
		}
		stopping := g.stopping
		g.mu.Unlock()
		f.Close()
		e.logf("engine %d (pid %d) exited: code %d err %v", g.i, cmd.Process.Pid, code, err)
		if code == 3 {
			e.observe("E-die")
		}
		if !stopping && ctx.Err() == nil {
			time.Sleep(time.Second)
			e.startEngine(ctx, g)
		}
	}()
}

func (e *Env) liveEngines() []*Engine {
	var l []*Engine
	for _, g := range e.Engines {
		g.mu.Lock()
		if g.up {
			l = append(l, g)
		}
		g.mu.Unlock()
	}
	return l
}

func (e *Env) waitUp(ctx context.Context, d time.Duration) bool {
	end := time.Now().Add(d)
	for time.Now().Before(end) && ctx.Err() == nil {
		n := 0
		for _, g := range e.Engines {
			if _, err := e.get(fmt.Sprintf("http://127.0.0.1:%d/healthz", g.port)); err == nil {
				n++
			}
		}
		if n == len(e.Engines) {
			return true
		}
		time.Sleep(time.Second)
	}
	return false
}

func (e *Env) get(u string) (string, error) {
	resp, err := e.client.Get(u)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 500 {
		return string(b), fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return string(b), nil
}

func (e *Env) login(ctx context.Context) error {
	for _, g := range e.Engines {
		resp, err := e.client.PostForm(fmt.Sprintf("http://127.0.0.1:%d/login", g.port), url.Values{"login": {"chaos-owner"}, "password": {os.Getenv("CHAOS_PW")}})
		if err != nil {
			return err
		}
		resp.Body.Close()
	}
	return nil
}

// stopAll ends the engines (SIGTERM; their containers keep running) and removes what the soak made.
func (e *Env) stopAll() {
	for _, g := range e.Engines {
		g.mu.Lock()
		g.stopping = true
		if g.up && g.cmd != nil {
			syscall.Kill(-g.pid, syscall.SIGTERM)
		}
		g.mu.Unlock()
	}
	time.Sleep(3 * time.Second)
	for _, g := range e.Engines {
		g.mu.Lock()
		if g.up && g.cmd != nil {
			syscall.Kill(-g.pid, syscall.SIGKILL)
		}
		g.mu.Unlock()
	}
}

func (e *Env) shutdown() {
	if e.Pool != nil {
		e.Pool.Close()
	}
}

// ---- report -----------------------------------------------------------------------------------------------------

func (e *Env) report() int {
	e.mu.Lock()
	var names []string
	for k := range e.counts {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	fmt.Fprintf(&b, "CHAOS SOAK REPORT  %s  plant=%q  seed=%d  duration=%s  floor=%d\n", time.Now().Format(time.RFC3339), e.Plant, e.Seed, time.Since(e.Start).Round(time.Second), e.Floor)
	fmt.Fprintf(&b, "owner actions through HTTP: %d (%.2f per second)\n", e.posts.Load(), float64(e.posts.Load())/time.Since(e.Start).Seconds())
	short := 0
	e.flight.Lock()
	avg := 0.0
	if e.flight.n > 0 {
		avg = float64(e.flight.sum) / float64(e.flight.n)
	}
	fmt.Fprintf(&b, "cards in flight (placed, not Done): average %.1f, lowest %d, over %d samples\n", avg, e.flight.min, e.flight.n)
	e.flight.Unlock()
	if e.Floor > 0 {
		if avg < 50 {
			e.finds = append(e.finds, fmt.Sprintf("floor: only %.1f cards in flight on average, the floor is 50", avg))
		}
		if rate := float64(e.posts.Load()) / time.Since(e.Start).Seconds(); rate < 1 {
			e.finds = append(e.finds, fmt.Sprintf("floor: %.2f owner actions per second, the floor is 1", rate))
		}
		if e.CheckEvery > 30*time.Second {
			e.finds = append(e.finds, "floor: the checker interval is over 30 s")
		}
	}
	fmt.Fprintf(&b, "%-26s %8s %9s\n", "fault", "fired", "observed")
	for _, n := range names {
		c := e.counts[n]
		mark := ""
		if e.Floor > 0 && c.Observed < int64(e.Floor) && !strings.HasPrefix(n, "load:") {
			mark = "   BELOW FLOOR"
			short++
		}
		fmt.Fprintf(&b, "%-26s %8d %9d%s\n", n, c.Fired, c.Observed, mark)
	}
	for _, g := range e.Engines {
		fmt.Fprintf(&b, "engine %d: %d starts, %d injected deaths, %d signal kills\n", g.i, g.starts, g.die, g.kills)
	}
	fmt.Fprintf(&b, "FINDINGS: %d\n", len(e.finds))
	for _, f := range e.finds {
		fmt.Fprintf(&b, "  %s\n", f)
	}
	e.mu.Unlock()
	out := b.String()
	fmt.Print(out)
	os.WriteFile(filepath.Join(e.Dir, "report.txt"), []byte(out), 0o644)
	js, _ := json.MarshalIndent(map[string]any{"counts": e.counts, "findings": e.finds, "plant": e.Plant}, "", " ")
	os.WriteFile(filepath.Join(e.Dir, "report.json"), js, 0o644)
	if len(e.finds) > 0 || short > 0 {
		return 1
	}
	return 0
}

// sameOrigin gives every write the Origin header the app requires of a write (a browser sends it by itself).
type sameOrigin struct{ next http.RoundTripper }

func (t sameOrigin) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet && r.Header.Get("Origin") == "" {
		r = r.Clone(r.Context())
		r.Header.Set("Origin", "http://"+r.URL.Host)
	}
	return t.next.RoundTrip(r)
}
