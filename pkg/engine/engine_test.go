package engine_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

type rig struct {
	t    *testing.T
	pool *pgxpool.Pool
	eng  engine.Engine
	fl   *fakes.Launcher
	ctx  context.Context
	user int64
}

// newRig: a migrated database, the generic seed (both demo projects), a fake launcher, the engine running with fast timings.
func newRig(t *testing.T, cfg engine.Config, with ...func(*engine.Deps)) *rig {
	t.Helper()
	dbtest.Parallel(t)
	dsn := dbtest.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hd := t.TempDir()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: hd, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, pool: pool, ctx: ctx, fl: fakes.New()}
	if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','test-owner') RETURNING id`).Scan(&r.user); err != nil {
		t.Fatal(err)
	}
	if cfg.Safety == 0 {
		cfg.Safety = 100 * time.Millisecond
	}
	if cfg.RunPoll == 0 {
		cfg.RunPoll = 100 * time.Millisecond
	}
	deps := engine.Deps{Launcher: r.fl, Evidence: evidence.Checker{}, Notify: store.Notifier{}}
	for _, f := range with {
		f(&deps)
	}
	r.eng, err = engine.New(pool, deps, cfg)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { r.eng.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done }) // runs before pool.Close (cleanups run last-in first-out)
	return r
}

func (r *rig) card(project, title string) int64 {
	r.t.Helper()
	var id int64
	err := r.pool.QueryRow(r.ctx, `WITH n AS (UPDATE ao.projects SET next_card_no=next_card_no+1 WHERE slug=$1 RETURNING id, next_card_no-1 AS no)
		, c AS (INSERT INTO ao.cards(project_id,no,title,stage_key,created_by) SELECT id,no,$2,'backlog',$3 FROM n RETURNING id), k AS (INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) SELECT id,'A1',1,'the work is done',true,'test',now() FROM c) SELECT id FROM c`, project, title, r.user).Scan(&id)
	if err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *rig) cmd(c contract.Command) (contract.Result, error) {
	if c.ID == "" {
		c.ID = fmt.Sprintf("t-%d", time.Now().UnixNano())
	}
	c.By, c.Role, c.Decider = contract.ActorID(r.user), "owner", true
	if c.Round == 0 {
		c.Round = -1
	}
	return engine.Apply(r.ctx, r.eng, r.pool, c)
}

func (r *rig) move(card int64, to string) error {
	_, err := r.cmd(contract.Command{Kind: "move", Card: card, ToStage: to})
	return err
}

type view struct {
	State, Detail, Node, Stage, Tag string
	Rounds                          string
}

func (r *rig) view(card int64) view {
	var v view
	if err := r.pool.QueryRow(r.ctx, `SELECT state, state_detail, coalesce(engine_node,''), stage_key, coalesce(blocked_tag,''), rounds::text FROM ao.cards WHERE id=$1`, card).Scan(&v.State, &v.Detail, &v.Node, &v.Stage, &v.Tag, &v.Rounds); err != nil {
		r.t.Fatal(err)
	}
	return v
}

// staysWaiting: for d the card goes round the waiting loop of an environment that is not ready (waiting_infra, then ready or starting while it is asked again) and is never
// Blocked, running or past the gate. A fixed sleep followed by one look at the state was a race: the loop is 400 ms in these rigs and the look could fall in the middle of a try.
func (r *rig) staysWaiting(card int64, d time.Duration) {
	r.t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		switch v := r.view(card); v.State {
		case "waiting_infra", "ready", "starting":
		default:
			r.t.Fatalf("the card left the waiting loop (it gave up, or went on): %+v", v)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

// waitFor: a wait on an event (a hook that fired, a container gone, a count reached) with a deadline; the test fails with what it waited for. A fixed sleep and one look at the state was a race on a loaded box.
func (r *rig) waitFor(what string, d time.Duration, ok func() bool) {
	r.t.Helper()
	for end := time.Now().Add(d); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatalf("waited %s for %s", d, what)
		}
	}
}

func (r *rig) waitState(card int64, want string, d time.Duration) view {
	r.t.Helper()
	end := time.Now().Add(d)
	var v view
	for time.Now().Before(end) {
		if v = r.view(card); v.State == want {
			return v
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.t.Fatalf("card %d: wanted state %s within %s, it is %+v", card, want, d, v)
	return v
}

func (r *rig) gate(card int64) contract.Command {
	var node string
	var place int
	r.pool.QueryRow(r.ctx, `SELECT engine_node, placement_seq FROM ao.cards WHERE id=$1`, card).Scan(&node, &place)
	return contract.Command{Card: card, Node: node, Placement: place, Round: -1}
}

func (r *rig) count(sql string, a ...any) int {
	var n int
	if err := r.pool.QueryRow(r.ctx, sql, a...).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// The walking skeleton through the engine: place, run, gate, approve, QA run, condition, Done.
func TestCardWalksToDone(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "walk")
	if err := r.move(id, "build"); err != nil {
		t.Fatal(err)
	}
	v := r.waitState(id, "waiting_gate", 10*time.Second)
	if v.Node != "n4" || !strings.Contains(v.Detail, "Waiting for you") {
		t.Fatalf("at the gate: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='approval' AND status='open'`, id); n != 1 {
		t.Fatalf("open approval items: %d", n)
	}
	c := r.gate(id)
	c.Kind = "approve"
	if _, err := r.cmd(c); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "done", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND chosen='approve'`, id); n != 1 {
		t.Fatalf("gate decisions: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open'`, id); n != 0 {
		t.Fatalf("inbox items still open: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1`, id); n < 8 {
		t.Fatalf("history rows: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='ok' AND slot_pool IS NULL`, id); n != 2 {
		t.Fatalf("finished runs with a released slot: %d", n)
	}
	deadline := time.Now().Add(3 * time.Second) // G3: removed after the commit, off the worker, so a moment later
	for len(r.fl.Names()) != 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	for _, name := range r.fl.Names() {
		t.Errorf("container %s was not removed", name)
	}
}

func TestMoveRulesAndRefusals(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "rules")
	err := r.move(id, "done")
	if rf, ok := err.(contract.Refusal); !ok || rf.Code != 409 || !strings.Contains(rf.Text, "does not allow") {
		t.Fatalf("backlog to done: %v", err)
	}
	if v := r.view(id); v.State != "idle" {
		t.Fatalf("a refused move changed the card: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.commands WHERE card_id=$1 AND status='dropped'`, id); n != 1 {
		t.Fatalf("the refusal must be recorded as dropped: %d", n)
	}
	_, err = engine.Apply(r.ctx, r.eng, r.pool, contract.Command{ID: "viewer-1", Kind: "move", Card: id, ToStage: "build", Round: -1})
	if rf, ok := err.(contract.Refusal); !ok || rf.Code != 403 {
		t.Fatalf("a sender with no move role: %v", err)
	}
	_, err = r.cmd(contract.Command{Kind: "frobnicate", Card: id})
	if rf, ok := err.(contract.Refusal); !ok || rf.Code != 501 {
		t.Fatalf("unknown command: %v", err)
	}
}

func TestGateStaleAndDuplicateCommands(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "gate")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 10*time.Second)
	c := r.gate(id)
	c.Kind, c.ID = "approve", "same-id"
	wrong := c
	wrong.ID, wrong.Node = "wrong-gate", "n6"
	if _, err := r.cmd(wrong); err == nil || err.(contract.Refusal).Code != 409 {
		t.Fatalf("approve at the wrong gate: %v", err)
	}
	if v := r.view(id); v.State != "waiting_gate" {
		t.Fatalf("a wrong-gate approve moved the card: %+v", v)
	}
	res, err := r.cmd(c)
	if err != nil || !res.Applied {
		t.Fatalf("approve: %+v %v", res, err)
	}
	res, err = r.cmd(c) // same command id again
	if err != nil || !res.Duplicate {
		t.Fatalf("approve twice with one id must be a duplicate no-op: %+v %v", res, err)
	}
	if n := r.count(`SELECT count(*) FROM ao.commands WHERE id='same-id'`); n != 1 {
		t.Fatalf("command rows: %d", n)
	}
	c.ID = "late" // a new id for a gate the card has left
	if _, err := r.cmd(c); err == nil || err.(contract.Refusal).Code != 409 {
		t.Fatalf("approve after the card moved on must be 409: %v", err)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND chosen='approve'`, id); n != 1 {
		t.Fatalf("decisions: %d", n)
	}
}

func TestSendBackCountsRoundsAndNeedsAPersonAtTheCap(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET review_rounds=2 WHERE slug='demo'`)
	id := r.card("demo", "rounds")
	r.move(id, "build")
	for round := 1; round <= 3; round++ {
		r.waitState(id, "waiting_gate", 10*time.Second)
		c := r.gate(id)
		c.Kind, c.Reason = "send_back", "not good enough"
		if _, err := r.cmd(c); err != nil {
			t.Fatal(err)
		}
		if round < 3 {
			continue
		}
	}
	v := r.waitState(id, "blocked", 10*time.Second)
	if v.Tag != "OWNER" || !strings.Contains(v.Detail, "needs a person") {
		t.Fatalf("third send-back with a cap of 2: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND status='waiting'`, id); n != 1 {
		t.Fatalf("engine decision rows: %d", n)
	}
	c := r.gate(id)
	c.Kind = "send_back"
	if _, err := r.cmd(c); err == nil {
		t.Fatal("a send-back without a reason must be refused")
	}
}

// Review rounds empty is no limit (owner Q1, 2026-11-14): the rounds are counted, and the card goes back as often as it is sent back; no person is asked.
func TestSendBackWithReviewRoundsEmptyHasNoLimit(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET review_rounds=NULL WHERE slug='demo'`)
	id := r.card("demo", "no limit")
	r.move(id, "build")
	for round := 1; round <= 4; round++ {
		r.waitState(id, "waiting_gate", 10*time.Second)
		c := r.gate(id)
		c.Kind, c.Reason = "send_back", "not good enough"
		if _, err := r.cmd(c); err != nil {
			t.Fatal(err)
		}
	}
	v := r.waitState(id, "waiting_gate", 10*time.Second)
	if !strings.Contains(v.Rounds, ": 4") {
		t.Fatalf("four send-backs are four counted rounds: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='engine'`, id); n != 0 {
		t.Fatalf("no limit asks no one: %d engine decisions", n)
	}
}

func TestExitTableRoutes(t *testing.T) {
	dbtest.Parallel(t)
	cases := []struct {
		name     string
		b        fakes.Behaviour
		state    string
		tag      string
		contains string
	}{
		{"auth failure", fakes.Behaviour{Exit: 11}, "blocked", "INFRA", "Authentication failed"},
		{"cap", fakes.Behaviour{Exit: 15}, "blocked", "AGENT", "stopped at a cap"},
		{"cap with its report", fakes.Behaviour{Exit: 15, Report: `{"stop_reason":"turn_cap","turns":7,"summary":"half done"}`}, "blocked", "AGENT", "Stopped at the turn cap after 7 turns. Last statement: half done."},
		{"contract error", fakes.Behaviour{Exit: 2}, "blocked", "INFRA", "Contract error"},
		{"rate limit waits on the chip", fakes.Behaviour{Exit: 12}, "waiting_provider", "", "Provider waiting: placeholder, retry at"},
		{"oom", fakes.Behaviour{Exit: 137, OOM: true}, "blocked", "INFRA", "ran out of memory"},
		{"could not finish is never retried", fakes.Behaviour{Result: `{"verdict":"could_not_finish","summary":"s","cause":"agent","needs":"no access"}`}, "blocked", "AGENT", "could not finish: no access"},
		{"could not finish, infra: the agent's own word, not a setup problem the product saw", fakes.Behaviour{Result: `{"verdict":"could_not_finish","summary":"s","cause":"infra","needs":"no browser, to read the page"}`}, "blocked", "AGENT", "the agent's own report; the product has not judged it"},
		{"could not finish, owner: the tile waits for the owner", fakes.Behaviour{Result: `{"verdict":"could_not_finish","summary":"s","cause":"owner","needs":"the card asks for two opposite things"}`}, "blocked", "OWNER", "Waits for you: the card asks for two opposite things"},
		{"exit 0 with no result", fakes.Behaviour{Result: ""}, "blocked", "AGENT", "without a typed result"},
		{"harness crash, retries used up", fakes.Behaviour{Exit: 13}, "blocked", "INFRA", "retries are used up"},
		{"stopped from outside (143, no cancel) is not an agent failure: retried, then Blocked INFRA in words", fakes.Behaviour{Exit: 143}, "blocked", "INFRA", "stopped from outside"},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, engine.Config{})
			c.b.After = 50 * time.Millisecond
			r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return c.b }
			id := r.card("demo", "exit")
			r.move(id, "build")
			v := r.waitState(id, c.state, 15*time.Second)
			if v.Tag != c.tag || !strings.Contains(v.Detail, c.contains) {
				t.Fatalf("%+v", v)
			}
			if c.state == "blocked" && r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND slot_pool IS NOT NULL`, id) != 0 {
				t.Fatal("a slot is still held")
			}
			if c.state == "blocked" && r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='failure'`, id) != 1 {
				t.Fatal("a block must open an Inbox item")
			}
		})
	}
}

func TestWipOneBuildSlotAndBlockedKeepsItsPlace(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	a, b := r.card("demo", "first"), r.card("demo", "second")
	r.move(a, "build")
	r.waitState(a, "waiting_gate", 10*time.Second)
	r.move(b, "build")
	v := r.waitState(b, "waiting_wip", 10*time.Second)
	var holder string
	r.pool.QueryRow(r.ctx, `SELECT 'DEMO-'||no FROM ao.cards WHERE id=$1`, a).Scan(&holder)
	if !strings.Contains(v.Detail, holder+" holds the only Build slot") {
		t.Fatalf("chip: %q", v.Detail)
	}
	if err := r.move(a, "blocked"); err == nil || err.(contract.Refusal).Code != 400 { // reason required
		t.Fatalf("blocked without a reason: %v", err)
	}
	if _, err := r.cmd(contract.Command{Kind: "move", Card: a, ToStage: "blocked", Reason: "parked"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond)
	if v := r.view(b); v.State != "waiting_wip" {
		t.Fatalf("a blocked card keeps its place, the second card must still wait: %+v", v)
	}
	if err := r.move(a, "backlog"); err != nil { // leaving the group releases the place
		t.Fatal(err)
	}
	r.waitState(b, "waiting_gate", 10*time.Second)
}

func TestQABugLoopsBackToBuildAndIsCounted(t *testing.T) {
	r := newRig(t, engine.Config{})
	n := 0
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		v := "pass"
		if s.Node == "n6" { // the QA check: a bug the first time
			n++
			if n == 1 {
				v = "bug"
			}
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: fmt.Sprintf(`{"verdict":%q}`, v)}
	}
	id := r.card("demo", "bug")
	r.move(id, "build")
	for i := 0; i < 2; i++ {
		r.waitState(id, "waiting_gate", 15*time.Second)
		c := r.gate(id)
		c.Kind = "approve"
		if _, err := r.cmd(c); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	r.waitState(id, "done", 15*time.Second)
	if v := r.view(id); !strings.Contains(v.Rounds, `"n7": 1`) {
		t.Fatalf("the QA bug loop must count one round: %s", v.Rounds)
	}
}

func TestARunWithNoProgressIsStoppedAndBlocksWithWords(t *testing.T) {
	r := newRig(t, engine.Config{TimeoutUnit: time.Second}) // the no-progress limit counts seconds here
	r.pool.Exec(r.ctx, `UPDATE ao.settings SET value='2' WHERE key='no_progress_minutes'`)
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	id := r.card("demo", "slow")
	r.move(id, "build")
	r.waitState(id, "running", 10*time.Second)
	v := r.waitState(id, "blocked", 15*time.Second)
	if v.Tag != "AGENT" || !strings.Contains(v.Detail, "no progress for 2 minutes") {
		t.Fatalf("%+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='timeout' AND slot_pool IS NULL`, id); n != 1 {
		t.Fatalf("run not marked timeout: %d", n)
	}
	r.waitFor("the container to be removed (it is removed after the commit, off the worker)", 10*time.Second, func() bool { return len(r.fl.Names()) == 0 })
}

// PAR-248: a run whose agent ended its turn to wait for a background job is not stopped for no progress; it goes on and hands in its result.
func TestARunWaitingForABackgroundJobIsNotStoppedAndHandsInItsResult(t *testing.T) {
	r := newRig(t, engine.Config{TimeoutUnit: time.Second}) // the no-progress limit counts seconds here
	r.pool.Exec(r.ctx, `UPDATE ao.settings SET value='2' WHERE key='no_progress_minutes'`)
	var starts atomic.Int32
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		after := 50 * time.Millisecond
		if starts.Add(1) == 1 {
			after = 5 * time.Second // more than twice the limit
		}
		return fakes.Behaviour{After: after, Result: `{"verdict":"pass"}`}
	}
	id := r.card("demo", "waits")
	r.move(id, "build")
	r.waitState(id, "running", 10*time.Second)
	var run int64
	if err := r.pool.QueryRow(r.ctx, `SELECT min(id) FROM ao.runs WHERE card_id=$1`, id).Scan(&run); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(r.ctx, `INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,1000,'wait','background jobs: 1 open: long build'), ($1,1001,'step_end','turn ended')`, run); err != nil {
		t.Fatal(err)
	}
	r.waitFor("the waiting run to end with its result", 15*time.Second, func() bool {
		return r.count(`SELECT count(*) FROM ao.runs WHERE id=$1 AND status IN ('ok','timeout')`, run) == 1
	})
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE id=$1 AND status='ok'`, run); n != 1 {
		t.Fatalf("the waiting run was stopped: %+v", r.view(id))
	}
}

// jobsOpenAfterTheTurn writes what the harness reports of a run whose agent ended its turn with a background job open.
func jobsOpenAfterTheTurn(t *testing.T, r *rig, run int64) {
	t.Helper()
	if _, err := r.pool.Exec(r.ctx, `INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,1000,'wait','background jobs: 1 open: forgotten helper'), ($1,1001,'step_end','turn ended')`, run); err != nil {
		t.Fatal(err)
	}
}

// helperLeftOpen writes what the harness reports, as recorded from the real CLI, when the agent has said its result is in and a background helper is still in a call: no step_end.
func helperLeftOpen(t *testing.T, r *rig, run int64) {
	t.Helper()
	if _, err := r.pool.Exec(r.ctx, `INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,1000,'tool','Agent {"run_in_background":true}'), ($1,1001,'wait','background jobs: 1 open: forgotten helper'),
		($1,1002,'tool','result ok'), ($1,1003,'tool','helper: Bash {}'), ($1,1004,'a','result handed in')`, run); err != nil {
		t.Fatal(err)
	}
}

// PAR-248: a run that handed in its result waits for nothing. An open job left behind holds it for the quiet time at the latest, and the hours limit does not throw its work away: in both
// cases the run is ended with its result taken and the card goes on by it.
func TestARunThatHandedInItsResultIsEndedWithItTaken(t *testing.T) {
	for _, c := range []struct {
		name  string
		cfg   engine.Config
		limit string // no_progress_minutes
		aged  bool
		words string
		left  func(*testing.T, *rig, int64)
	}{
		{name: "a job left open after the turn", cfg: engine.Config{TimeoutUnit: time.Second}, limit: "2", words: "written nothing of its own", left: jobsOpenAfterTheTurn},
		{name: "a helper left open, no end of turn written", cfg: engine.Config{TimeoutUnit: time.Second}, limit: "2", words: "written nothing of its own", left: helperLeftOpen},
		{name: "the hours limit", cfg: engine.Config{}, limit: "100000", aged: true, words: "had run 6 h", left: jobsOpenAfterTheTurn},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, c.cfg)
			r.pool.Exec(r.ctx, `UPDATE ao.settings SET value=$1 WHERE key='no_progress_minutes'`, c.limit)
			r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
				return fakes.Behaviour{After: time.Hour, Result: `{"verdict":"pass"}`, HandedIn: true}
			}
			id := r.card("demo", "handed in")
			r.move(id, "build")
			r.waitState(id, "running", 10*time.Second)
			var run int64
			if err := r.pool.QueryRow(r.ctx, `SELECT min(id) FROM ao.runs WHERE card_id=$1`, id).Scan(&run); err != nil {
				t.Fatal(err)
			}
			c.left(t, r, run)
			sql := `UPDATE ao.runs SET result='{"verdict":"pass"}' WHERE id=$1`
			if c.aged {
				sql = `UPDATE ao.runs SET result='{"verdict":"pass"}', started_at=now()-interval '7 hours' WHERE id=$1`
			}
			if _, err := r.pool.Exec(r.ctx, sql, run); err != nil {
				t.Fatal(err)
			}
			r.waitState(id, "waiting_gate", 15*time.Second)
			if n := r.count(`SELECT count(*) FROM ao.runs WHERE id=$1 AND status='ok' AND exit_code=0`, run); n != 1 {
				t.Fatalf("the run did not end well: %+v", r.view(id))
			}
			if n := r.count(`SELECT count(*) FROM ao.history WHERE run_id=$1 AND action='run.ended_with_result' AND strpos(summary, $2) > 0 AND strpos(summary, 'background job was still open') > 0`, run, c.words); n != 1 {
				t.Fatalf("the history does not say why the run was ended: %d", n)
			}
			r.waitFor("the container to be removed", 10*time.Second, func() bool { return len(r.fl.Names()) == 0 })
		})
	}
}

// PAR-248: the result of an earlier run of the session is not this run's: a wake for a missing result or an owner's answer waits for its own job like a first run.
func TestANewWakeStillWaitsForItsBackgroundJob(t *testing.T) {
	for _, asks := range []bool{false, true} {
		name := "a missing result asked for"
		if asks {
			name = "an owner's answer"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t, engine.Config{TimeoutUnit: time.Second})
			r.pool.Exec(r.ctx, `UPDATE ao.settings SET value='2' WHERE key='no_progress_minutes'`)
			var starts atomic.Int32
			r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
				if starts.Add(1) > 1 {
					return fakes.Behaviour{After: 5 * time.Second, Result: `{"verdict":"pass"}`} // more than twice the limit
				}
				if asks {
					r.pool.Exec(r.ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body, options)
						SELECT 'ask:'||r.run_key, 'question', r.card_id, r.id, r.agent_id, 'Which colour?', 'Which colour?', '["red","blue"]' FROM ao.runs r WHERE r.run_key=$1`, s.RunKey)
				}
				return fakes.Behaviour{After: 50 * time.Millisecond}
			}
			id := r.card("demo", "woken again")
			r.move(id, "build")
			if asks {
				r.waitState(id, "waiting_owner", 10*time.Second)
				item := r.count(`SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='question' AND status='open'`, id)
				if _, err := r.cmd(contract.Command{Kind: "answer", Card: id, Item: int64(item), Option: "blue"}); err != nil {
					t.Fatal(err)
				}
			}
			r.waitFor("the second run", 10*time.Second, func() bool {
				return r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='running' AND id > (SELECT min(id) FROM ao.runs WHERE card_id=$1)`, id) == 1
			})
			run := int64(r.count(`SELECT max(id) FROM ao.runs WHERE card_id=$1`, id))
			jobsOpenAfterTheTurn(t, r, run)
			r.waitFor("the waiting run to end", 15*time.Second, func() bool {
				return r.count(`SELECT count(*) FROM ao.runs WHERE id=$1 AND status IN ('ok','timeout')`, run) == 1
			})
			if n := r.count(`SELECT count(*) FROM ao.runs WHERE id=$1 AND status='ok'`, run); n != 1 {
				t.Fatalf("the waiting run was stopped: %+v", r.view(id))
			}
		})
	}
}

// The horizon (fn-must M4): a run that has lived run_horizon_hours (6) is stopped whatever it is doing, and its card is Blocked for the OWNER with the words. The no-progress limit is set out of
// reach, so only the horizon can end it.
func TestARunPastTheHorizonIsStoppedAndBlocksTheCardForTheOwner(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.pool.Exec(r.ctx, `UPDATE ao.settings SET value='100000' WHERE key='no_progress_minutes'`)
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	id := r.card("demo", "endless")
	r.move(id, "build")
	r.waitState(id, "running", 10*time.Second)
	if _, err := r.pool.Exec(r.ctx, `UPDATE ao.runs SET started_at=now()-interval '7 hours' WHERE card_id=$1 AND status='running'`, id); err != nil {
		t.Fatal(err)
	}
	v := r.waitState(id, "blocked", 15*time.Second)
	if v.Tag != "OWNER" || !strings.Contains(v.Detail, "ran 6 h without finishing") {
		t.Fatalf("the horizon must Block the card for the owner, with the words: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='timeout'`, id); n != 1 {
		t.Fatalf("the run is not marked timeout: %d", n)
	}
}

func TestVanishedContainerBlocksAndRerunStartsAgain(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	id := r.card("demo", "vanish")
	r.move(id, "build")
	r.waitState(id, "running", 10*time.Second)
	for _, n := range r.fl.Names() {
		r.fl.Vanish(n)
	}
	v := r.waitState(id, "blocked", 10*time.Second)
	if v.Tag != "INFRA" || !strings.Contains(v.Detail, "vanished") {
		t.Fatalf("%+v", v)
	}
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	if _, err := r.cmd(contract.Command{Kind: "rerun", Card: id}); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 10*time.Second)
	if n := r.count(`SELECT count(DISTINCT run_key) FROM ao.runs WHERE card_id=$1 AND node_id='n3'`, id); n != 2 {
		t.Fatalf("a re-run is a new attempt with its own key: %d", n)
	}
}

func TestCancelStopsTheRun(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	id := r.card("demo", "cancel")
	r.move(id, "build")
	r.waitState(id, "running", 10*time.Second)
	if _, err := r.cmd(contract.Command{Kind: "cancel", Card: id}); err != nil {
		t.Fatal(err)
	}
	v := r.view(id)
	if v.State != "blocked" || v.Detail != "Cancelled by test-owner" {
		t.Fatalf("%+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='cancelled' AND slot_pool IS NULL`, id); n != 1 {
		t.Fatalf("cancelled runs: %d", n)
	}
	if _, err := r.cmd(contract.Command{Kind: "cancel", Card: id}); err == nil {
		t.Fatal("cancel with nothing running must be refused")
	}
	r.waitFor("the container to be removed (it is removed after the commit, off the worker)", 10*time.Second, func() bool { return len(r.fl.Names()) == 0 })
}

func TestSlotsAndPause(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.pool.Exec(r.ctx, `UPDATE ao.settings SET value='true' WHERE key='paused'`)
	id := r.card("demo", "paused")
	r.move(id, "build")
	v := r.waitState(id, "waiting_infra", 10*time.Second)
	if !strings.Contains(v.Detail, "Paused") {
		t.Fatalf("%+v", v)
	}
	if r.fl.TotalStarts() != 0 {
		t.Fatal("a container started while paused")
	}
	r.pool.Exec(r.ctx, `UPDATE ao.settings SET value='false' WHERE key='paused'; UPDATE ao.cards SET due_at=now() WHERE id=`+fmt.Sprint(id))
	r.waitState(id, "waiting_gate", 15*time.Second)
}

func TestHealthReportsLoopAndBlocked(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.waitFor("the loop to tick once", 10*time.Second, func() bool { return r.eng.Health(r.ctx).LoopAgeSeconds <= 5 })
	h := r.eng.Health(r.ctx)
	if h.LoopAgeSeconds > 5 || h.Blocked != 0 || h.LastError != "" {
		t.Fatalf("%+v", h)
	}
	// a test that cannot fail proves nothing: give it something to count
	id := r.card("demo", "blocked for health")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 10*time.Second)
	r.cmd(contract.Command{Kind: "move", Card: id, ToStage: "blocked", Reason: "for the health test"})
	h = r.eng.Health(r.ctx)
	if h.Blocked != 1 || h.LastError != "" {
		t.Fatalf("one card is blocked and health says %+v", h)
	}
}

func TestSecondProjectRunsOnTheSameCode(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("second", "other project")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 15*time.Second)
	c := r.gate(id)
	c.Kind = "approve"
	r.cmd(c)
	r.waitState(id, "done", 15*time.Second)
}

// (design 12) Only the owner role passes a gate. A member may move cards (the workflow's owner row) but cannot approve or send back; the card stays at its gate.
func TestOnlyTheOwnerRolePassesAGate(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "gate")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 10*time.Second)
	for _, kind := range []string{"approve", "send_back"} {
		c := r.gate(id)
		c.Kind, c.ID, c.By, c.Role, c.Decider, c.Reason = kind, "member-"+kind, contract.ActorID(r.user), "owner", false, "no"
		_, err := engine.Apply(r.ctx, r.eng, r.pool, c)
		if rf, ok := err.(contract.Refusal); !ok || rf.Code != 403 || !strings.Contains(rf.Text, "only the owner") {
			t.Fatalf("a member's %s: %v", kind, err)
		}
	}
	if v := r.view(id); v.State != "waiting_gate" {
		t.Fatalf("a refused member moved the card: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='gate'`, id); n != 0 {
		t.Fatalf("a member's refused command left %d decisions", n)
	}
	c := r.gate(id)
	c.Kind = "approve"
	if _, err := r.cmd(c); err != nil { // the owner role still passes
		t.Fatal(err)
	}
	r.waitState(id, "done", 10*time.Second)
}

// (design 4.5) Exit 143 with no cancel set is a stop from outside (podman stop, a host shutdown). It is an infrastructure event, never the agent's fault:
// the run is tried again like exit 137 and the first run says so in its reason. Before, exit 143 was "not in the exit table" and the card was Blocked with no retry.
func TestAStopFromOutsideIsRetriedNotBlamedOnTheAgent(t *testing.T) {
	r := newRig(t, engine.Config{})
	first := true
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		if first {
			first = false
			return fakes.Behaviour{After: 50 * time.Millisecond, Exit: 143}
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	id := r.card("demo", "stopped")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 15*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='failed' AND fail_tag='INFRA' AND reason LIKE '%stopped from outside%143%'`, id); n != 1 {
		t.Fatalf("the stopped run must end failed, INFRA, saying it was stopped from outside: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, id); n != 2 {
		t.Fatalf("a second run must follow: %d runs", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND summary LIKE '%not in the exit table%'`, id); n != 0 {
		t.Fatal("143 must be in the exit table")
	}
}

// A closed failure item can never re-run a card. The person who pressed Re-run on an old Inbox item (a second tab, a stale page) must be told it is closed;
// the card, Blocked again by a newer failure, is not theirs to restart from the old request.
func TestAClosedFailureItemCannotReRunTheCard(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Exit: 11}
	} // auth failure: Blocked INFRA at once
	id := r.card("demo", "closed item")
	r.move(id, "build")
	r.waitState(id, "blocked", 10*time.Second)
	var first int64
	r.pool.QueryRow(r.ctx, `SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='failure' AND status='open'`, id).Scan(&first)
	if first == 0 {
		t.Fatal("no open failure item")
	}
	if _, err := r.cmd(contract.Command{Kind: "rerun", Card: id, Item: first}); err != nil {
		t.Fatalf("Re-run from the open item: %v", err)
	}
	var second int64
	for i := 0; i < 200 && second == 0; i++ { // blocked again by the same failure: a NEW item
		r.pool.QueryRow(r.ctx, `SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='failure' AND status='open' AND id<>$2`, id, first).Scan(&second)
		time.Sleep(50 * time.Millisecond)
	}
	r.waitState(id, "blocked", 10*time.Second)
	if second == 0 {
		t.Fatal("the new failure opened no new item")
	}
	runs := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, id)
	_, err := r.cmd(contract.Command{Kind: "rerun", Card: id, Item: first}) // the old, closed request
	refused409(t, "Re-run from a closed item", err)
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, id); n != runs {
		t.Fatalf("a closed item started a run: %d -> %d", runs, n)
	}
	if _, err := r.cmd(contract.Command{Kind: "rerun", Card: id, Item: second}); err != nil {
		t.Fatalf("the open item must work: %v", err)
	}
}

// node.retries (design 4.5) belongs to exit 13 and 137. A rate-limit wait starts a new run, but it is not a retry: a harness crash after it still gets its one retry.
func TestAProviderWaitDoesNotSpendARetry(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.pool.Exec(r.ctx, `UPDATE ao.settings SET value='0' WHERE key='backoff_minutes'`)
	var n atomic.Int32
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		switch n.Add(1) {
		case 1:
			return fakes.Behaviour{After: 50 * time.Millisecond, Exit: 12}
		case 2:
			return fakes.Behaviour{After: 50 * time.Millisecond, Exit: 13}
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	id := r.card("demo", "provider wait")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 20*time.Second)
	if got := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, id); got != 3 {
		t.Fatalf("rate limit, crash, then the retry: want 3 runs, got %d", got)
	}
}

// Finding 1 of the slice-3 review: a harness that could not continue the card's earlier conversation starts a new one and says so in its report (session_note). The card says so too: a
// history row on the card for that run, whatever the run's outcome.
func TestAHarnessNoteAboutTheConversationIsOnTheCard(t *testing.T) {
	dbtest.Parallel(t)
	const note = "The earlier conversation of this card is not in this harness, so this run started a new one."
	for _, c := range []struct {
		name  string
		b     fakes.Behaviour
		state string
	}{
		{"a run that finished", fakes.Behaviour{Result: `{"verdict":"pass"}`, Report: `{"session_note":"` + note + `"}`}, "waiting_gate"},
		{"a run that failed", fakes.Behaviour{Exit: 15, Report: `{"stop_reason":"turn_cap","session_note":"` + note + `"}`}, "blocked"},
		{"a run with no note", fakes.Behaviour{Result: `{"verdict":"pass"}`, Report: `{"session_note":""}`}, "waiting_gate"},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, engine.Config{})
			c.b.After = 50 * time.Millisecond
			r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return c.b }
			id := r.card("demo", "note")
			r.move(id, "build")
			r.waitState(id, c.state, 15*time.Second)
			want := 1
			if strings.Contains(c.name, "no note") {
				want = 0
			}
			if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='run.session' AND summary=$2`, id, note); want == 1 && n != 1 {
				t.Fatalf("the note is on the card %d times, want once", n)
			}
			if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='run.session'`, id); n != want {
				t.Fatalf("session rows on the card: %d, want %d", n, want)
			}
		})
	}
}

// What the harness says it received (its /outbox/received.json) is recorded beside the launcher's half when a card's run ends, through the one store function the chat runner uses too.
func TestACardRunRecordsWhatTheHarnessReceived(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`, Received: `{"source":"fake","skills":["a\u0000"],"junk":{"x":1}}`}
	}
	id := r.card("demo", "received")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 15*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND received->'harness'->'skills'->>0='a'`, id); n != 1 {
		t.Fatalf("runs with the harness half recorded: %d, want 1", n)
	}
}
