package runs_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy/runs"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/ops"
)

// The deputy-owner's runner (pkg/deputy/runs) over the real engine: the next card of the owner's order, one start per place, and the stops that reach the phone.

type phone struct {
	mu   sync.Mutex
	sent []string
}

func (p *phone) Notify(_ context.Context, _, text string, _ int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, text)
	return nil
}

func (r *rig) runner() *runs.Runs {
	return &runs.Runs{DB: r.pool, Engine: r.eng, Alerts: ops.Store{DB: r.pool}}
}

func (r *rig) project(slug string) (id int64) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, `SELECT id FROM ao.projects WHERE slug=$1`, slug).Scan(&id); err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *rig) keys(cards ...int64) (out []string) {
	r.t.Helper()
	for _, c := range cards {
		var k string
		if err := r.pool.QueryRow(r.ctx, `SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, c).Scan(&k); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, k)
	}
	return out
}

func (r *rig) saveOrder(cards ...int64) {
	r.t.Helper()
	if err := r.runner().SaveOrder(r.ctx, r.project("demo"), r.keys(cards...), contract.ActorID(r.user)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) tickRuns(x *runs.Runs) {
	r.t.Helper()
	if err := x.Tick(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) passing() {
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
}

// noGates takes the owner's gate out of the demo workflow.
func (r *rig) noGates() {
	r.exec(`WITH v AS (INSERT INTO ao.workflow_versions(workflow_id, version, graph, graph_sha256, note, created_by)
		SELECT w.id, cur.version+1, jsonb_set(cur.graph::jsonb, '{nodes,3,cfg,gate}', '"none"'), cur.graph_sha256, 'no gate', cur.created_by
		FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id JOIN ao.workflow_versions cur ON cur.id=w.current_version_id WHERE p.slug='demo' RETURNING id, workflow_id)
		UPDATE ao.workflows SET current_version_id=v.id FROM v WHERE ao.workflows.id=v.workflow_id`)
}

// A1 and A6: with a limit of one, three cards go one after the other to Done with nobody at the screen, and the last one stops the run.
func TestTheNextCardStartsByItselfUntilTheLastIsDone(t *testing.T) {
	r := runRig(t, 1)
	r.noGates()
	r.passing()
	a, b, c := r.card("demo", "first"), r.card("demo", "second"), r.card("demo", "third")
	r.saveOrder(b, a, c)
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() { r.runner().Watch(ctx, 100*time.Millisecond); close(done) }()
	defer func() { cancel(); <-done }()
	for _, id := range []int64{b, a, c} {
		r.waitState(id, "done", 30*time.Second)
	}
	var order string
	if err := r.pool.QueryRow(r.ctx, `SELECT string_agg(card_id::text, ',' ORDER BY id) FROM ao.history WHERE action='card.moved' AND after->>'role'='deputy-owner' AND summary LIKE '%the next card of the owner''s order%'`).Scan(&order); err != nil {
		t.Fatal(err)
	}
	var want string
	r.pool.QueryRow(r.ctx, `SELECT $1::bigint||','||$2::bigint||','||$3::bigint`, b, a, c).Scan(&want)
	if order != want {
		t.Fatalf("started by the deputy-owner: %s, want %s", order, want)
	}
	r.await("the last card stops the run", 10*time.Second, func() bool {
		return r.count(`SELECT count(*) FROM ao.alerts WHERE cause='deputy_runs' AND resolved_at IS NULL AND text LIKE '%the last card of the order is Done%'`) == 1
	})
}

func (r *rig) await(what string, d time.Duration, ok func() bool) {
	r.t.Helper()
	for end := time.Now().Add(d); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatalf("timed out: %s", what)
		}
	}
}

func (r *rig) started() int {
	return r.count(`SELECT count(*) FROM ao.history WHERE action='card.moved' AND after->>'role'='deputy-owner'`)
}

// Conditions 2 and 3: as many cards as places, and one start per place whoever ticks and however often.
func TestOneStartPerPlace(t *testing.T) {
	r := runRig(t, 2)
	r.passing()
	cards := []int64{r.card("demo", "1"), r.card("demo", "2"), r.card("demo", "3"), r.card("demo", "4")}
	r.saveOrder(cards...)
	var wg sync.WaitGroup
	for range 4 { // two runners, and a restart between two ticks is one more runner
		wg.Add(1)
		go func() {
			defer wg.Done()
			x := r.runner()
			for range 5 {
				if err := x.Tick(r.ctx); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if n := r.started(); n != 2 {
		t.Fatalf("starts with two places: %d", n)
	}
	r.waitState(cards[0], "waiting_gate", 10*time.Second)
	r.tickRuns(r.runner()) // cards at the gate hold their places
	if n := r.started(); n != 2 {
		t.Fatalf("starts while both wait at the gate: %d", n)
	}
	for _, c := range cards[2:] {
		if v := r.view(c); v.State != "idle" {
			t.Errorf("a third card left the Backlog: %+v", v)
		}
	}
}

// A3: each stop is told to the phone once, goes on after Resume (or the answer), and a later stop is told again.
func TestEachStopReachesThePhoneOnce(t *testing.T) {
	r := runRig(t, 5)
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	r.exec(`INSERT INTO ao.users(id, login, display_name, role, password_hash, ntfy_topic) VALUES ($1,'t','T','owner','x','topic')`, r.user)
	p := &phone{}
	n := &ops.Notifier{DB: r.pool, Send: p}
	x, demo, by := r.runner(), r.project("demo"), contract.ActorID(r.user)
	step := func(what string, told int, contains string) {
		t.Helper()
		for range 2 {
			r.tickRuns(x)
			if err := n.Once(r.ctx); err != nil {
				t.Fatal(err)
			}
		}
		if len(p.sent) != told || told > 0 && !strings.Contains(p.sent[told-1], contains) {
			t.Fatalf("%s: told %d, want %d (%q): %q", what, len(p.sent), told, contains, p.sent)
		}
	}
	resume := func() {
		t.Helper()
		if err := x.Resume(r.ctx, demo, by); err != nil {
			t.Fatal(err)
		}
	}

	bare := r.card("demo", "no criteria")
	r.exec(`DELETE FROM ao.card_criteria WHERE card=$1`, bare)
	r.saveOrder(bare)
	step("no criteria", 1, "has no acceptance criteria")
	r.exec(`INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) VALUES ($1,'A1',1,'x',true,'test',now())`, bare)
	step("still stopped", 1, "")
	resume()
	r.await("started after Resume", 10*time.Second, func() bool { r.tickRuns(x); return r.started() == 1 })

	if err := r.move(bare, "backlog"); err != nil {
		t.Fatal(err)
	}
	step("taken out by hand", 2, "was taken out of work by hand")
	resume()
	r.await("started again", 10*time.Second, func() bool { r.tickRuns(x); return r.started() == 2 })
	step("no stop after Resume", 2, "")

	item := r.question(bare, "spending")
	step("a never-alone question", 3, "needs your answer")
	if v, err := x.Read(r.ctx, demo); err != nil || len(v.Asks) != 1 {
		t.Fatalf("asks: %+v %v", v.Asks, err)
	}
	r.exec(`UPDATE ao.inbox_items SET status='resolved' WHERE id=$1`, item)
	step("answered", 3, "")
	if o := r.count(`SELECT count(*) FROM ao.alerts WHERE cause='deputy_runs' AND resolved_at IS NULL`); o != 0 {
		t.Fatalf("alerts still open: %d", o)
	}

	r.at(bare, "n2", "ready", "build", "")
	r.blockTwice(bare)
	step("a second block at the same step", 4, "is blocked a second time")
	resume()
	step("Resume forgets the blocks before it", 4, "")

	if err := x.Pause(r.ctx, demo, by); err != nil {
		t.Fatal(err)
	}
	r.exec(`UPDATE ao.cards SET state='done', done_at=now() WHERE id=$1`, bare)
	step("paused: nothing is told", 4, "")
	resume()
	step("the last card Done", 5, "the last card of the order is Done")

	added := r.card("demo", "added without criteria")
	r.exec(`DELETE FROM ao.card_criteria WHERE card=$1`, added)
	r.saveOrder(added)
	resume() // no tick before the next one finds the new stop
	step("a stop right after Resume", 6, "has no acceptance criteria")
}

// blockTwice writes what two blocks of one card at one step write.
func (r *rig) blockTwice(card int64) {
	for range 2 {
		r.exec(`INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary,after) SELECT created_by,'card','card.blocked',project_id,id,'no access','{"node":"n3","tag":"INFRA"}' FROM ao.cards WHERE id=$1`, card)
	}
	r.exec(`UPDATE ao.cards SET state='blocked', blocked_from_stage='build', blocked_tag='INFRA' WHERE id=$1`, card)
}

// The engine's own block says at which step and with which tag: what the second-block stop counts.
func TestABlockNamesItsStepAndTag(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{Result: `{"verdict":"could_not_finish","summary":"s","cause":"agent","needs":"no access"}`}
	}
	c := r.card("demo", "blocks")
	if err := r.move(c, "build"); err != nil {
		t.Fatal(err)
	}
	r.waitState(c, "blocked", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='card.blocked' AND after->>'node'='n3' AND after->>'tag'='AGENT' AND after->>'cmd' IS NULL`, c); n != 1 {
		t.Fatalf("block rows that name the step and tag: %d", n)
	}
}

// A4: without the tick, without an order or while paused the runner starts nothing.
func TestNoTickNoOrderOrPausedStartsNothing(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.passing()
	c := r.card("demo", "one")
	x, demo, by := r.runner(), r.project("demo"), contract.ActorID(r.user)
	r.tickRuns(x)
	r.tick("demo")
	r.saveOrder(c)
	r.tickRuns(x)
	r.tick("demo", [2]string{"backlog", "build"})
	if err := x.Pause(r.ctx, demo, by); err != nil {
		t.Fatal(err)
	}
	r.tickRuns(x)
	r.exec(`UPDATE ao.cards SET run_position=NULL`)
	if err := x.Resume(r.ctx, demo, by); err != nil {
		t.Fatal(err)
	}
	r.tickRuns(x)
	if v := r.view(c); v.State != "idle" || r.started() != 0 {
		t.Fatalf("a card was started: %+v", v)
	}
}

// The order takes only open cards of the project, each once.
func TestTheOrderTakesOnlyOpenCardsOfTheProject(t *testing.T) {
	r := newRig(t, engine.Config{})
	a, other := r.card("demo", "a"), r.card("second", "other")
	x, demo, by := r.runner(), r.project("demo"), contract.ActorID(r.user)
	r.saveOrder(a)
	for name, keys := range map[string][]string{"another project's": r.keys(a, other), "twice": r.keys(a, a), "unknown": {"DEMO-999"}} {
		if err := x.SaveOrder(r.ctx, demo, keys, by); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if n := r.count(`SELECT count(*) FROM ao.cards WHERE run_position IS NOT NULL`); n != 1 {
		t.Fatalf("a refused order changed the order: %d", n)
	}
}

// A closed card (PAR-41) leaves the order: the next one is started, and the closed one cannot be added again.
func TestAClosedCardLeavesTheOrderAndTheNextOneStarts(t *testing.T) {
	r := runRig(t, 1)
	r.passing()
	a, b, c := r.card("demo", "first"), r.card("demo", "second"), r.card("demo", "third")
	r.saveOrder(a, b, c)
	r.tickRuns(r.runner())
	r.close(b)
	r.waitState(a, "waiting_gate", 10*time.Second)
	r.exec(`UPDATE ao.projects SET wip_limit=2 WHERE slug='demo'`)
	r.tickRuns(r.runner())
	if v := r.view(c); v.State == "idle" || r.started() != 2 {
		t.Fatalf("the card after the closed one: %+v, starts %d", v, r.started())
	}
	if n := r.count(`SELECT count(*) FROM ao.project_runs WHERE stopped<>''`); n != 0 {
		t.Fatal("the closed card stopped the run")
	}
	if err := r.runner().SaveOrder(r.ctx, r.project("demo"), r.keys(a, b), contract.ActorID(r.user)); err == nil {
		t.Fatal("a closed card was put into the order")
	}
}

// Where only the owner starts cards: closing takes back the open "Start X next?" and the card after it is proposed.
func TestClosingTheProposedCardProposesTheNextOne(t *testing.T) {
	r := newRig(t, engine.Config{})
	a, b := r.card("demo", "first"), r.card("demo", "second")
	r.saveOrder(a, b)
	r.tickRuns(r.runner())
	asked := func(card int64, status string) int {
		return r.count(`SELECT count(*) FROM ao.decisions d JOIN ao.inbox_items i ON i.decision_id=d.id WHERE d.card_id=$1 AND d.status=$2`, card, status)
	}
	if asked(a, "waiting") != 1 {
		t.Fatal("the first card was not proposed")
	}
	r.close(a)
	r.tickRuns(r.runner())
	if asked(a, "superseded") != 1 || asked(b, "waiting") != 1 || r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open'`, a) != 0 {
		t.Fatal("the closed card's proposal stands, or the next card was not proposed")
	}
	if _, err := r.runner().Propose(r.ctx, r.keys(a)[0], 0); err == nil {
		t.Fatal("a closed card was proposed")
	}
}
