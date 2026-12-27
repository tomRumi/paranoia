// Package engine is the tick state machine on Postgres (design 4). A card's position is its row; one tick does one
// node transition in one transaction; nothing is replayed. The guard rails G1-G8 are listed at the places that keep them,
// and ci/engine holds the adversarial suite that proves they bite.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/store"
)

// Engine is the narrow interface the rest of the product sees (design 4.10).
type Engine interface {
	// Place puts a card from Backlog (or Blocked) at the entry of a work stage: pins the workflow version, counts the placement up.
	Place(ctx context.Context, tx pgx.Tx, card int64, stage string, by contract.ActorID) error
	// Command applies one command inside tx (design 4.9). A Refusal error with Result.Recorded set must still be committed.
	Command(ctx context.Context, tx pgx.Tx, c contract.Command) (contract.Result, error)
	// Run is the tick loop and the janitor, until ctx ends.
	Run(ctx context.Context) error
	// Health is loop age, max overdue and blocked count.
	Health(ctx context.Context) contract.Health
	// Janitor removes the containers a crash left behind (what the loop does every JanitorEvery); with dry set it only says which. The rule is written once, in pkg/engine/janitor.go.
	Janitor(ctx context.Context, dry bool) ([]Action, error)
}

// tick engine
type eng struct {
	pool *pgxpool.Pool
	d    Deps
	cfg  Config

	sys     int64 // the system actor
	wake    chan struct{}
	last    atomic.Int64 // unix nano of the last loop turn
	lastErr atomic.Value

	gmu     sync.Mutex
	graphs  map[int64]*graph.Graph
	reduced graph.Reduced
	smu     sync.Mutex // one sweep of everything at a time, cmu one sweep of a card (sweep.go)
	cmu     sync.Mutex

	bg sync.WaitGroup // after-commit work in flight (stopping and removing containers)
}

// New returns the engine. The system actor must exist (created by `ao seed` or the first `ao admin set-password`).
func New(pool *pgxpool.Pool, d Deps, cfg Config) (Engine, error) {
	cfg.defaults()
	e := &eng{pool: pool, d: d, cfg: cfg, wake: make(chan struct{}, 1), graphs: map[int64]*graph.Graph{}}
	if _, err := pool.Exec(context.Background(), `INSERT INTO ao.actors(kind,name) VALUES ('system','system') ON CONFLICT (name) DO NOTHING`); err != nil {
		return nil, err
	}
	if err := pool.QueryRow(context.Background(), `SELECT id FROM ao.actors WHERE name='system' AND kind='system'`).Scan(&e.sys); err != nil {
		return nil, err
	}
	e.last.Store(time.Now().UnixNano())
	return e, nil
}

// Tx wraps a pgx transaction whose X panics on error. A panic inside a transition is caught by the step and handled like
// any other failure (rollback, reason, attempts), so no error is ignored. After() registers work that must happen only
// after the commit (G3).
type Tx struct {
	pgx.Tx
	ctx  context.Context
	post *after
}

// after is the work a transaction leaves for after its commit. Neither kind holds a lock of the transaction that registered it.
type after struct {
	removals []func()                // stopping and removing containers (podman): runs off the committer, bounded (G3)
	wakes    []func(context.Context) // statements on the rows of OTHER cards: runs in the committer, bounded, a lost one is corrected by the card's own due time
}

// After registers f to run after a successful commit (a podman call: off the caller).
func (t Tx) After(f func()) { t.post.removals = append(t.post.removals, f) }

// Wake registers a statement that touches other cards' rows, to run once this transaction has committed. THE lock order of the engine: inside a transaction a card's row is the only
// card row it touches, and a transaction waits for no other card's row while it holds its own. A wake-up inside the transaction (an UPDATE of every card that waits for a slot) made
// two transactions that each held a card wait for the other's: 24 "deadlock detected" in a 4 h soak, on board moves and, unseen, on ticks.
func (t Tx) Wake(f func(context.Context)) { t.post.wakes = append(t.post.wakes, f) }

// X executes and panics on error.
func (t Tx) X(sql string, a ...any) pgconn.CommandTag {
	ct, err := t.Exec(t.ctx, sql, a...)
	if err != nil {
		panic(err)
	}
	return ct
}

// Q1 runs a single-row query into dst and panics on error (pgx.ErrNoRows included: use QueryRow directly to tell).
func (t Tx) Q1(sql string, args []any, dst ...any) {
	if err := t.QueryRow(t.ctx, sql, args...).Scan(dst...); err != nil {
		panic(err)
	}
}

func secs(d time.Duration) string { return fmt.Sprintf("%.3f seconds", d.Seconds()) }

// ---- the loop ---------------------------------------------------------------------------------------------

func (e *eng) Run(ctx context.Context) error {
	go e.listen(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // the janitor talks to podman too, so it has its own goroutine: a hung call there holds no worker, and no card
		defer wg.Done()
		e.janitorLoop(ctx)
	}()
	wg.Add(1)
	go func() { // the sweep removes directories and images: its own goroutine too
		defer wg.Done()
		e.sweepLoop(ctx)
	}()
	for i := 0; i < e.cfg.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.loop(ctx)
		}()
	}
	wg.Wait()
	e.bg.Wait() // after-commit work is bounded (stopRemove), so this ends
	return ctx.Err()
}

// afterCommit runs the work a committed transaction registered (G3: only after the commit). It runs OFF the worker: a podman stop or rm that hangs ends at its
// own bound (stopRemove) and holds nobody, neither the worker that committed nor the command that asked. A lost removal is the janitor's.
func (e *eng) afterCommit(p *after) {
	for _, f := range p.wakes { // the wake-ups hold nothing and are quick: the committer does them, so a test (and a person) sees the woken cards at once
		ctx, cancel := context.WithTimeout(context.Background(), e.cfg.TxTimeout)
		guard(func() error { f(ctx); return nil })
		cancel()
	}
	if len(p.removals) == 0 {
		return
	}
	e.bg.Add(1)
	go func() {
		defer e.bg.Done()
		for _, f := range p.removals {
			guard(func() error { f(); return nil }) // a call that panics must not take the process down (G2): the janitor removes what this one did not
		}
	}()
}

// retryBackoff is the unit of the pause before a failed attempt is tried again (attempt n waits n units).
const retryBackoff = 2 * time.Second

func pauseFor(attempt int) time.Duration { return time.Duration(attempt) * retryBackoff }

// leaseFor is how long a claim holds a card while its transition runs: the bound of a transition plus the pause for this attempt. A transition that asks for an outside call gets a new hold
// when it commits (tick), which covers the call and its answer. Derived, so no second number can drift from the bound: a lease shorter than the step lets a second claim burn the
// attempts of a start that is still within its bound and Block a healthy card.
func (e *eng) leaseFor(attempt int) time.Duration {
	if naive.On("lease") { // A10: the lease is only the pause, shorter than the step it guards (the old 2 s x attempt)
		return pauseFor(attempt)
	}
	return e.cfg.TxTimeout + pauseFor(attempt)
}

// callHold is how long a claim holds a card from the commit that asks for an outside call. The claim's own hold began with the transaction, and the step so far may have used most of
// its bound: the new one covers what runs after the commit (the wakes), the call, its answer and the pause, so no second claim sends a call that is still running.
func (e *eng) callHold(bound time.Duration, wakes, attempt int) time.Duration {
	if naive.On("lease") {
		return pauseFor(attempt)
	}
	return max(bound, e.cfg.TxTimeout) + e.cfg.TxTimeout*time.Duration(1+wakes) + pauseFor(attempt)
}

func (e *eng) janitorLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(e.cfg.JanitorEvery):
		}
		e.janitorRound(ctx)
	}
}

// janitorRound is one round of the janitor: its own looks, then the re-run of cards whose project's image changed.
func (e *eng) janitorRound(ctx context.Context) {
	e.janitor(ctx)
	if err := e.rerunOnNewImage(ctx); err != nil && ctx.Err() == nil {
		e.lastErr.Store(err.Error())
	}
}

func (e *eng) loop(ctx context.Context) {
	born := time.Now()
	for ctx.Err() == nil {
		if naive.On("plant_dead_loop") && time.Since(born) > 90*time.Second { // soak plant: the loop is dead, and Health below keeps saying it is not
			<-ctx.Done()
			return
		}
		e.last.Store(time.Now().UnixNano())
		for ctx.Err() == nil {
			did, err := e.step(ctx)
			if err != nil { // infrastructure (database down, ...): card-level failures never get here
				e.lastErr.Store(err.Error())
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
				}
				break
			}
			if !did {
				break
			}
		}
		select {
		case <-ctx.Done():
		case <-e.wake:
		case <-time.After(time.Duration(e.sleepSeconds(ctx) * float64(time.Second))):
		}
	}
}

// sleepSeconds is how long the loop may sleep: until the next card of any project that can move is due, at most the safety interval, at least 50 ms.
func (e *eng) sleepSeconds(ctx context.Context) float64 {
	wait := e.cfg.Safety.Seconds()
	var w *float64
	qctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	_ = e.pool.QueryRow(qctx, `SELECT extract(epoch FROM min(greatest(coalesce(due_at, now()), coalesce(claimed_until, now()))) - now())
		FROM ao.cards WHERE state IN `+actionable+` AND `+movable).Scan(&w)
	cancel()
	if w != nil && *w < wait {
		wait = *w
	}
	return max(0.05, wait)
}

// listen turns NOTIFY into a nudge. It only nudges; the tick decides (the 5 s safety poll corrects a lost one).
func (e *eng) listen(ctx context.Context) {
	store.Listen(ctx, e.pool, "ao", func() {
		select {
		case e.wake <- struct{}{}:
		default:
		}
	})
}

// movable is the one rule of which cards the engine may move: an archived project moves nothing (provision.Archive). Claim, the loop's wait and Health all read it, so none counts
// a card the claim would never take (the loop spun at 20 Hz on one, and Health called it overdue). It names the cards table unaliased.
const movable = `NOT EXISTS (SELECT 1 FROM ao.projects p WHERE p.id=cards.project_id AND p.archived_at IS NOT NULL)`

const actionable = `('ready','starting','running','waiting_wip','waiting_slot','waiting_infra','waiting_provider','waiting_children','waiting_research')`

// A card at an owner gate (waiting_gate) is in none of these: it has no timer. It waits for the owner as long as it takes; only his answer (a command) moves it.

// step = claim (short transaction, commits the attempt counter BEFORE any work: G1) + run (one transition, one transaction).
func (e *eng) step(ctx context.Context) (bool, error) {
	c, did, err := e.claim(ctx)
	if err != nil || c == nil {
		return did, err
	}
	if h := e.cfg.Hooks; h != nil && h.Claimed != nil {
		h.Claimed(ctx, c.ID)
	}
	return true, e.run(ctx, c)
}

// claimed is one claim of a card. Attempts says how many tries the card has used; it is NOT the claim's identity, because a command resets it to 0 and the next claim moves it to the
// same value again, so a stale claim and a new one would look alike. Lease, the time this claim set as the end of its lease, is its identity: every claim sets a new one and every
// command that takes the card over clears it.
type claimed struct {
	ID       int64
	Node     string
	State    string
	Attempts int
	Lease    *time.Time
}

func (e *eng) claim(ctx context.Context) (*claimed, bool, error) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := e.pool.Begin(cctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(context.Background())
	var c claimed
	var last string
	claimable := actionable
	if naive.On("plant_stall") { // soak plant: a card that waits for a WIP place is never looked at again (a lost wake-up that nothing corrects)
		claimable = strings.Replace(actionable, "'waiting_wip',", "", 1)
	}
	err = tx.QueryRow(cctx, `SELECT id, coalesce(engine_node,''), state, attempts, coalesce(last_error,'') FROM ao.cards
		WHERE state IN `+claimable+` AND coalesce(due_at,'-infinity') <= now() AND coalesce(claimed_until,'-infinity') < now()
		AND `+movable+`
		ORDER BY `+PriorityRank+` DESC, coalesce(waiting_since, created_at), id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&c.ID, &c.Node, &c.State, &c.Attempts, &last)
	if err == pgx.ErrNoRows {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	if c.Attempts >= e.cfg.MaxAttempts { // blocked with words; the card never runs again until a person acts
		why := fmt.Sprintf("gave up after %d attempts at %s; last: %s", c.Attempts, c.Node, last)
		if last == "" || last == inProgress {
			why = fmt.Sprintf("gave up after %d attempts at %s; the engine died or hung during the transition", c.Attempts, c.Node)
		}
		var post after
		if err := guard(func() error { x := Tx{tx, cctx, &post}; e.block(x, e.loadCard(x, c.ID), "INFRA", why); return nil }); err != nil {
			return nil, false, err
		}
		if err := tx.Commit(cctx); err != nil {
			return nil, true, err
		}
		e.afterCommit(&post)
		return nil, true, nil
	}
	if naive.On("claim") { // breakfixture builds only (A10)
		return &c, true, nil
	}
	// lease and counter: if this process dies, the card is retried later (backoff grows with the counter)
	if err := tx.QueryRow(cctx, `UPDATE ao.cards SET attempts = attempts+1, last_error = $2, claimed_until = now() + $3::interval WHERE id=$1 RETURNING claimed_until`,
		c.ID, inProgress, secs(e.leaseFor(c.Attempts+1))).Scan(&c.Lease); err != nil {
		return nil, false, err
	}
	c.Attempts++
	return &c, true, tx.Commit(cctx)
}

const inProgress = "attempt in progress"

func (e *eng) janitorOnce() {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	e.janitor(ctx)
}

// call is an outside call a transition asks for (container inspect, launch, connector verbs). The one rule for all of them (design 4.3): the transition commits what
// it knows (a run 'starting', an effect 'started'), do() runs with NO lock held, and apply() commits its answer in a new transaction under the same fence. A crash
// between the two leaves the first commit; the next claim asks again by the same name or key.
type call struct {
	bound time.Duration // how long do() may run; zero: the transaction bound (TxTimeout). A connector ask sets it with connectorBound
	do    func(ctx context.Context) (any, error)
	apply func(x Tx, c *card, res any, err error) error // err is the call's
	done  func()                                        // when the tick is over, whatever happened (nil: nothing)
}

// run is one tick of a claimed card. Failure (error, panic, timeout) rolls the open transaction back (G2) and is counted against the card unless it was not the
// card's fault.
func (e *eng) run(ctx context.Context, cl *claimed) error {
	if err := e.tick(ctx, cl); err != nil {
		return e.failAttempt(ctx, *cl, err)
	}
	return nil
}

// bound gives one phase of a tick its own TxTimeout (G4). The phases do not share one: a call that used its whole bound must still leave its answer time to commit.
// The lease of a claim derives from it (leaseFor): a slow tick is a slow call.
func (e *eng) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if naive.On("txtimeout") { // A10: no bound on a transition (G4)
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, e.cfg.TxTimeout)
}

// tick: a transition in one transaction and, when it asked for an outside call, the call and its answer.
func (e *eng) tick(ctx context.Context, cl *claimed) error {
	var ask *call
	var lease *time.Time
	pctx, cancel := e.bound(ctx)
	ran, err := e.inTx(pctx, *cl, func(x Tx) error {
		c := e.loadCard(x, cl.ID)
		e.hook(pctx, x, "begin", c)
		if err := e.transition(pctx, x, c); err != nil {
			return err
		}
		e.hook(pctx, x, "before_commit", c)
		if ask = c.ask; ask == nil {
			e.release(x, cl.ID)
			return nil
		}
		// Under the same fence; the new value is this claim's identity from here on (cl), and a rollback leaves the old one.
		hold := e.callHold(ask.bound, len(x.post.wakes), cl.Attempts)
		return x.QueryRow(x.ctx, `UPDATE ao.cards SET claimed_until = clock_timestamp() + $2::interval WHERE id=$1 RETURNING claimed_until`, cl.ID, secs(hold)).Scan(&lease)
	})
	cancel()
	if err != nil || !ran || ask == nil {
		return err
	}
	cl.Lease = lease
	if ask.done != nil {
		defer guard(func() error { ask.done(); return nil }) // the cleanup after the answer is a dependency's call too: a panic in it is one failed attempt (G2), not the end of the process
	}
	cctx, cancel := e.boundOf(ctx, ask.bound)
	var res any
	cerr := guard(func() (err error) { res, err = ask.do(cctx); return })
	cancel()
	actx, cancel := e.bound(ctx)
	defer cancel()
	_, err = e.inTx(actx, *cl, func(x Tx) error {
		c := e.loadCard(x, cl.ID)
		e.hook(actx, x, "after_call", c) // the window of design 4.6: the outside call is done, its answer is not recorded; a process that dies here leaves the effect row `started`
		if err := ask.apply(x, c, res, cerr); err != nil {
			return err
		}
		e.release(x, cl.ID)
		return nil
	})
	return err
}

// boundOf is bound for a phase that may take longer than TxTimeout, a connector call (connectorBound); zero is TxTimeout.
func (e *eng) boundOf(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 || naive.On("txtimeout") {
		return e.bound(ctx)
	}
	return context.WithTimeout(ctx, d)
}

// release ends a claim: the tick is done, so the attempt counter, the lease and the last error go (G1).
func (e *eng) release(x Tx, id int64) {
	x.X(`UPDATE ao.cards SET attempts=0, claimed_until=NULL, last_error=NULL, updated_at=now() WHERE id=$1`, id)
}

// inTx runs f in one transaction on the card's row under the fence (G1): only the claim that set cl.Lease may act (the counter alone repeats: see claimed). FOR UPDATE waits for a command
// that holds the row (SKIP LOCKED would skip a card whose attempt is already burned); the WHERE is checked again after the wait, so a claim that lost the card to
// another claim or to a command finds no row and ran is false. Work registered with After runs once the commit is done (G3).
func (e *eng) inTx(ctx context.Context, cl claimed, f func(x Tx) error) (ran bool, err error) {
	ptx, err := e.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer ptx.Rollback(context.Background())
	var fence int64
	if err := ptx.QueryRow(ctx, `SELECT id FROM ao.cards WHERE id=$1 AND attempts=$2 AND claimed_until IS NOT DISTINCT FROM $3 AND state IN `+actionable+` FOR UPDATE`, cl.ID, cl.Attempts, cl.Lease).Scan(&fence); err == pgx.ErrNoRows {
		return false, nil
	} else if err != nil {
		return false, err
	}
	var post after
	if err := guard(func() error { return f(Tx{ptx, ctx, &post}) }); err != nil {
		return true, err
	}
	if err := ptx.Commit(ctx); err != nil {
		return true, err
	}
	e.hookAfterCommit(cl.ID)
	e.afterCommit(&post)
	return true, nil
}

// failAttempt: a tick failed after its transaction was rolled back. A broken connection gives the attempt back (G5); anything else is the card's, and is recorded.
func (e *eng) failAttempt(ctx context.Context, cl claimed, terr error) error {
	var pu *podmanUnknown
	if errors.As(terr, &pu) { // the launch could not learn whether the container exists: it must not start another one, and it is not the card's fault
		return e.refund(cl, ", due_at=now()+$3::interval, state_detail=$4", secs(podmanRetry), podmanWaiting(pu.err))
	}
	// the engine itself is being stopped (SIGTERM): the step was cut short by us, not by the card (design 4.5 "App SIGTERM: in-flight transitions finish or roll back")
	if (infra(terr) || ctx.Err() != nil) && !naive.On("refund") { // the database connection broke, the card did nothing wrong: give the attempt back (G5; A10 switches it off)
		if err := e.refund(cl, ""); err != nil {
			return terr
		}
		return nil
	}
	if naive.On("claim") {
		e.pool.Exec(context.Background(), `UPDATE ao.cards SET attempts=attempts+1, claimed_until=now()+(attempts+1)*interval '2 seconds' WHERE id=$1`, cl.ID)
		cl.Attempts++
	}
	// record why (history is append-only; the card keeps the last error for the "gave up" text)
	msg := cut.Keep(terr.Error())
	// The attempt is over, so the lease (which guards against a dead claimer) shrinks to the pause before the next try.
	_, err := e.pool.Exec(context.Background(), `WITH u AS (UPDATE ao.cards SET last_error=$2, claimed_until=now()+$6::interval WHERE id=$1 AND attempts=$3 AND claimed_until IS NOT DISTINCT FROM $7 RETURNING id, project_id)
		INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) SELECT $4,'infra','engine.attempt_failed',project_id,id,'attempt '||$3||' at '||$5||': '||$2 FROM u`, cl.ID, msg, cl.Attempts, e.sys, cl.Node, secs(pauseFor(cl.Attempts)), cl.Lease)
	return err // only a failure to record the failure is an infrastructure error
}

// refund gives back the attempt a claim burned (G5): the card did nothing wrong. set adds assignments (numbered from $3) to the same UPDATE, for a card that
// waits instead of failing. It retries for a while; if the database stays away the claim's lease runs out and the attempt is burned, which is the safe side.
func (e *eng) refund(cl claimed, set string, args ...any) error {
	var err error
	for i := 0; i < 10; i++ {
		if _, err = e.pool.Exec(context.Background(), `UPDATE ao.cards SET attempts=greatest(attempts-1,0), claimed_until=NULL`+set+` WHERE id=$1 AND attempts=$2 AND claimed_until IS NOT DISTINCT FROM $`+fmt.Sprint(len(args)+3), append(append([]any{cl.ID, cl.Attempts}, args...), cl.Lease)...); err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return err
}

// guard runs f and turns a panic into its error: Tx.X panics on a database error, and that ends one attempt, never the process (G2). The one place that recovers.
func guard(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if naive.On("recover") { // A10: a panic in a transition takes the process down (G2)
				panic(r)
			}
			if re, ok := r.(error); ok {
				err = re
			} else {
				err = fmt.Errorf("panic: %v", r)
			}
		}
	}()
	return f()
}

// infra tells a broken database connection, or a transaction the database itself undid (deadlock, serialization failure: pg class 40), from a card that fails. A slow step (deadline)
// is the card's fault. With the lock order written at Tx.Wake the engine's own statements cannot deadlock; another writer's still can, and it is not the card's doing either.
func infra(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return strings.HasPrefix(pe.Code, "08") || strings.HasPrefix(pe.Code, "57P") || strings.HasPrefix(pe.Code, "40")
	}
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || pgconn.SafeToRetry(err)
}

// hookAfterCommit is the fault point between a commit and the work that follows it (G3): a process that dies here leaves the after-commit work to the janitor.
func (e *eng) hookAfterCommit(card int64) {
	if e.cfg.Hooks != nil && e.cfg.Hooks.At != nil {
		var ref CardRef
		e.pool.QueryRow(context.Background(), `SELECT id, uid::text, title, coalesce(engine_node,''), state FROM ao.cards WHERE id=$1`, card).Scan(&ref.ID, &ref.UID, &ref.Title, &ref.Node, &ref.State)
		e.cfg.Hooks.At(context.Background(), nil, "after_commit", ref)
	}
}

func (e *eng) hook(ctx context.Context, tx Tx, point string, c *card) {
	if e.cfg.Hooks != nil && e.cfg.Hooks.At != nil {
		e.cfg.Hooks.At(ctx, tx.Tx, point, CardRef{ID: c.ID, UID: c.UID, Title: c.Title, Node: c.Node, State: c.State})
	}
}

// Health reads loop age, max overdue and the blocked count (the watchdog's input).
func (e *eng) Health(ctx context.Context) contract.Health {
	h := contract.Health{LoopAgeSeconds: time.Since(time.Unix(0, e.last.Load())).Seconds()}
	if naive.On("plant_dead_loop") {
		h.LoopAgeSeconds = 0.2
	}
	if v, ok := e.lastErr.Load().(string); ok {
		h.LastError = v
	}
	// The watchdog's figures (design 4.1). An error here is reported, never swallowed: a health that cannot count must not say 0.
	if err := e.pool.QueryRow(ctx, `SELECT coalesce(extract(epoch FROM (max(now()-coalesce(due_at, now())) FILTER (WHERE state IN `+actionable+` AND `+movable+` AND coalesce(due_at,'-infinity') <= now()))),0),
		count(*) FILTER (WHERE state NOT IN ('idle','done','blocked')), count(*) FILTER (WHERE state='blocked') FROM ao.cards`).Scan(&h.MaxOverdueSecs, &h.Active, &h.Blocked); err != nil {
		h.LastError = "health: " + err.Error()
		e.lastErr.Store(h.LastError)
	}
	return h
}

// notify nudges the loops of every engine process.
func notify(tx Tx) { tx.X(`SELECT pg_notify('ao','')`) }

// cardGraph is the workflow the card runs: its pinned version without the steps its choice leaves out.
func (e *eng) cardGraph(ctx context.Context, tx Tx, c *card) *graph.Graph {
	return e.reducedFor(ctx, tx, c.WFV, c.Choice)
}

func (e *eng) reducedFor(ctx context.Context, tx Tx, version int64, choice []byte) *graph.Graph {
	g, err := e.reduced.For(version, e.graphFor(ctx, tx, version), choice)
	if err != nil {
		panic(err)
	}
	return g
}

func (e *eng) graphFor(ctx context.Context, tx Tx, id int64) *graph.Graph {
	e.gmu.Lock()
	g := e.graphs[id]
	e.gmu.Unlock()
	if g != nil {
		return g
	}
	var b []byte
	tx.Q1(`SELECT graph FROM ao.workflow_versions WHERE id=$1`, []any{id}, &b)
	g, err := graph.Parse(b)
	if err != nil {
		panic(err)
	}
	e.gmu.Lock()
	e.graphs[id] = g // versions are immutable: cached by id for good
	e.gmu.Unlock()
	return g
}
