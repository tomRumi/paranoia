package engine

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// irig is a seeded database and an engine that is NOT running its loop: the test drives step() and janitor() itself, so the interleaving is the test's.
type irig struct {
	t    *testing.T
	pool *pgxpool.Pool
	e    *eng
	fl   *fakes.Launcher
	ctx  context.Context
	user int64
}

func newIRig(t *testing.T, cfg Config) *irig {
	t.Helper()
	dbtest.Parallel(t)
	dsn := dbtest.New(t)
	ctx := context.Background()
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	r := &irig{t: t, pool: pool, ctx: ctx, fl: fakes.New()}
	if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','test-owner') RETURNING id`).Scan(&r.user); err != nil {
		t.Fatal(err)
	}
	en, err := New(pool, Deps{Launcher: r.fl, Evidence: evidence.Checker{}, Notify: store.Notifier{}}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.e = en.(*eng)
	return r
}

func (r *irig) card(title string) int64 {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.ctx, `WITH n AS (UPDATE ao.projects SET next_card_no=next_card_no+1 WHERE slug='demo' RETURNING id, next_card_no-1 AS no)
		, c AS (INSERT INTO ao.cards(project_id,no,title,stage_key,created_by) SELECT id,no,$1,'backlog',$2 FROM n RETURNING id), k AS (INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) SELECT id,'A1',1,'the work is done',true,'test',now() FROM c) SELECT id FROM c`, title, r.user).Scan(&id); err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *irig) place(card int64) {
	r.t.Helper()
	if _, err := Apply(r.ctx, r.e, r.pool, contract.Command{ID: "p" + time.Now().String(), Kind: "move", Card: card, ToStage: "build", By: contract.ActorID(r.user), Role: "owner", Round: -1}); err != nil {
		r.t.Fatal(err)
	}
}

// The fence must WAIT for a row that a command holds. With SKIP LOCKED it skipped the card: the claim had already burned an attempt, and three such
// misses blocked a healthy card ("gave up after 3 attempts"). Here a command-like transaction holds the card between the claim and the transition.
func TestFenceWaitsForALockedRowInsteadOfBurningTheAttempt(t *testing.T) {
	r := newIRig(t, Config{})
	id := r.card("fence")
	r.place(id)
	var wg sync.WaitGroup
	r.e.cfg.Hooks = &Hooks{Claimed: func(ctx context.Context, card int64) {
		tx, err := r.pool.Begin(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := tx.Exec(ctx, `SELECT id FROM ao.cards WHERE id=$1 FOR UPDATE`, card); err != nil {
			t.Error(err)
		}
		wg.Add(1)
		go func() { defer wg.Done(); time.Sleep(400 * time.Millisecond); tx.Commit(ctx) }()
	}}
	did, err := r.e.step(r.ctx)
	wg.Wait()
	if err != nil || !did {
		t.Fatalf("step: %v %v", did, err)
	}
	var node, state string
	var attempts int
	r.pool.QueryRow(r.ctx, `SELECT coalesce(engine_node,''), state, attempts FROM ao.cards WHERE id=$1`, id).Scan(&node, &state, &attempts)
	if node == "n2" && state == "ready" || attempts != 0 {
		t.Fatalf("the transition was skipped while a command held the row (node %s, state %s, attempts %d): the attempt is burned", node, state, attempts)
	}
}

// A database error is not "no such run". The janitor must do nothing when it cannot ask.
func TestJanitorDoesNothingWhenTheDatabaseCannotAnswer(t *testing.T) {
	r := newIRig(t, Config{})
	r.fl.Start(r.ctx, contract.WakeSpec{Name: "ao-live", RunKey: "ao-live"})
	r.fl.Age("ao-live", time.Hour)
	r.pool.Close() // the database is unreachable from here on
	r.e.janitor(r.ctx)
	if got := r.fl.Names(); len(got) != 1 {
		t.Fatalf("the janitor removed a container while Postgres was unreachable: %v left", got)
	}
}

// G1 (the fence): only the claim that moved the attempt counter to its own value may act. Another claim took the card over after this one (the counter moved on):
// this one must leave the card alone. The breakfixture build with AO_NAIVE=fence lets any claim act, and this test goes red (A10).
func TestAStaleClaimCannotAct(t *testing.T) {
	r := newIRig(t, Config{})
	id := r.card("stale")
	r.place(id)
	r.e.cfg.Hooks = &Hooks{Claimed: func(ctx context.Context, card int64) {
		if _, err := r.pool.Exec(ctx, `UPDATE ao.cards SET attempts=attempts+1 WHERE id=$1`, card); err != nil {
			t.Error(err)
		}
	}}
	if _, err := r.e.step(r.ctx); err != nil {
		t.Fatal(err)
	}
	var node, state string
	r.pool.QueryRow(r.ctx, `SELECT coalesce(engine_node,''), state FROM ao.cards WHERE id=$1`, id).Scan(&node, &state)
	if node != "n2" || state != "ready" {
		t.Fatalf("a claim that lost the card acted anyway: node %s, state %s", node, state)
	}
}

// The fence is the claim, not the counter. A command that takes the card over resets the counter to 0 and clears the lease; the next claim moves the counter to 1 again. A claim that
// was in flight all that time (a slow podman call) then saw "its" counter and acted on a card that had moved on: it ended a cancelled run as a success and sent the card to the
// gate, and the run the new claim had written stayed 'starting' for ever (found by the chaos soak on the final code: invariant run-has-position).
func TestAClaimThatWasReplacedByACommandAndANewClaimCannotAct(t *testing.T) {
	r := newIRig(t, Config{})
	id := r.card("aba")
	r.place(id)
	r.e.cfg.Hooks = &Hooks{Claimed: func(ctx context.Context, card int64) {
		for _, q := range []string{
			`UPDATE ao.cards SET attempts=0, claimed_until=NULL WHERE id=$1`,                        // the command
			`UPDATE ao.cards SET attempts=1, claimed_until=now()+interval '30 seconds' WHERE id=$1`, // the next claim: same counter, another claim
		} {
			if _, err := r.pool.Exec(ctx, q, card); err != nil {
				t.Error(err)
			}
		}
	}}
	if _, err := r.e.step(r.ctx); err != nil {
		t.Fatal(err)
	}
	var node, state string
	r.pool.QueryRow(r.ctx, `SELECT coalesce(engine_node,''), state FROM ao.cards WHERE id=$1`, id).Scan(&node, &state)
	if node != "n2" || state != "ready" {
		t.Fatalf("a claim that a command and a newer claim had replaced acted anyway: node %s, state %s", node, state)
	}
}

// The fence covers the launch too: a claim that lost the card (the counter moved on) must not start a container, whatever the run row says.
func TestAStaleClaimCannotLaunch(t *testing.T) {
	r := newIRig(t, Config{})
	id := r.card("stale launch")
	r.place(id)
	for i := 0; i < 2; i++ { // stage node, then the agent node: the run is written and 'starting'
		if _, err := r.e.step(r.ctx); err != nil {
			t.Fatal(err)
		}
	}
	var status string
	r.pool.QueryRow(r.ctx, `SELECT status FROM ao.runs WHERE card_id=$1`, id).Scan(&status)
	if status != "starting" {
		t.Fatalf("the run should be written and not started yet: %q", status)
	}
	r.e.cfg.Hooks = &Hooks{Claimed: func(ctx context.Context, card int64) {
		if _, err := r.pool.Exec(ctx, `UPDATE ao.cards SET attempts=attempts+1 WHERE id=$1`, card); err != nil {
			t.Error(err)
		}
	}}
	if _, err := r.e.step(r.ctx); err != nil {
		t.Fatal(err)
	}
	if n := r.fl.TotalStarts(); n != 0 {
		t.Fatalf("a claim that lost the card started a container (%d starts)", n)
	}
}

// A transaction the database undid (a deadlock with another writer, a serialization failure) is not the card's fault and not a failed command: the attempt is given back and the
// command is applied again (verification 2).
func TestADeadlockIsInfrastructureNotTheCardsFault(t *testing.T) {
	dbtest.Parallel(t)
	for _, code := range []string{"40P01", "40001"} {
		if !infra(&pgconn.PgError{Code: code}) {
			t.Errorf("sqlstate %s is the database undoing a transaction: it must be infrastructure", code)
		}
	}
	if infra(&pgconn.PgError{Code: "23505"}) {
		t.Error("a unique violation is the card's own")
	}
}

// flakyBegin is a pool whose first n transactions are undone by the database (a deadlock with another writer: nothing was changed).
type flakyBegin struct {
	pool *pgxpool.Pool
	n    int
}

func (f *flakyBegin) Begin(ctx context.Context) (pgx.Tx, error) {
	if f.n > 0 {
		f.n--
		return nil, &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
	}
	return f.pool.Begin(ctx)
}

// A command that met a deadlock changed nothing and is applied again (a click must not end in a raw SQL error); a database that keeps undoing it ends in the error after three tries.
func TestACommandThatMetADeadlockIsAppliedAgain(t *testing.T) {
	r := newIRig(t, Config{})
	cmd := func(id string, card int64) contract.Command {
		return contract.Command{ID: id, Kind: "move", Card: card, ToStage: "build", By: contract.ActorID(r.user), Role: "owner", Round: -1}
	}
	a := r.card("deadlock once")
	if res, err := Apply(r.ctx, r.e, &flakyBegin{r.pool, 2}, cmd("dl-1", a)); err != nil || !res.Applied {
		t.Fatalf("a command that met two deadlocks must go through at the third try: %+v %v", res, err)
	}
	b := r.card("deadlock for ever")
	if _, err := Apply(r.ctx, r.e, &flakyBegin{r.pool, 5}, cmd("dl-2", b)); err == nil {
		t.Fatal("a database that undoes every try must end in an error, not a loop")
	}
}
