package engine_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/ready"
)

// Finding 2 (design 4.5, R15): the second and later wake of an agent on a card CONTINUE its session. The first wake is a `start`; a retry after an infrastructure failure, a
// Re-run after a stop at a cap, and a Re-run after a kill are all `deliver`: the launcher then gives the run the same /state and /work. A new `start` for each of them (the old
// behaviour: the verb was always `start`) is a fresh session on a fresh directory, and the work done so far is out of reach.
func TestEveryWakeAfterTheFirstContinuesTheSession(t *testing.T) {
	r := newRig(t, engine.Config{})
	var mu sync.Mutex
	var verbs []string
	exits := []int{137, 15, 0} // killed from outside (retried by the engine), stopped at a cap (Blocked, Re-run), then a good run
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		mu.Lock()
		defer mu.Unlock()
		verbs = append(verbs, s.Verb)
		i := len(verbs) - 1
		if i >= len(exits) {
			i = len(exits) - 1
		}
		if exits[i] == 0 {
			return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Exit: exits[i]}
	}
	id := r.card("demo", "continue")
	r.move(id, "build")
	r.waitState(id, "blocked", 15*time.Second) // wake 1 killed, wake 2 (the retry) stops at a cap
	if _, err := r.cmd(contract.Command{Kind: "rerun", Card: id}); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 15*time.Second)
	mu.Lock()
	defer mu.Unlock()
	want := []string{"start", "deliver", "deliver"}
	if len(verbs) != len(want) {
		t.Fatalf("wakes: %v, want %v", verbs, want)
	}
	for i := range want {
		if verbs[i] != want[i] {
			t.Fatalf("wakes: %v, want %v", verbs, want)
		}
	}
}

// Another agent on the same card, and the same agent on another card, have sessions of their own: their first wake is a `start`.
func TestADifferentCardStartsItsOwnSession(t *testing.T) {
	r := newRig(t, engine.Config{})
	var mu sync.Mutex
	verbs := map[string]string{}
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		mu.Lock()
		verbs[s.CardTitle] = s.Verb
		mu.Unlock()
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET wip_limit=10`)
	a, b := r.card("demo", "card a"), r.card("demo", "card b")
	r.move(a, "build")
	r.waitState(a, "waiting_gate", 15*time.Second)
	r.move(b, "build")
	r.waitState(b, "waiting_gate", 15*time.Second)
	mu.Lock()
	defer mu.Unlock()
	if verbs["card a"] != "start" || verbs["card b"] != "start" {
		t.Fatalf("each card's first wake is a start: %v", verbs)
	}
}

// Design 5.5: a run that ends its turn (exit 0) with a question open for the owner parks the card instead of routing it on. The run is `parked` and says why, its slot is free, its
// container is gone, the card waits in waiting_owner with the question as its chip and keeps its WIP place, and nothing routes it until a person acts.
func TestARunThatEndedItsTurnByAskingParksTheCard(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		// what the broker's ask_owner does during the run: one Inbox row of kind question for this run, and nothing else
		r.pool.Exec(r.ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body, options)
			SELECT 'ask:'||r.run_key, 'question', r.card_id, r.id, r.agent_id, 'May I delete the old table?', 'May I delete the old table?', '["yes","no"]' FROM ao.runs r WHERE r.run_key=$1`, s.RunKey)
		return fakes.Behaviour{After: 50 * time.Millisecond} // exit 0, no result: an agent that asked has no verdict yet
	}
	id := r.card("demo", "ask")
	r.move(id, "build")
	v := r.waitState(id, "waiting_owner", 10*time.Second)
	if v.Detail != "Waiting for you: May I delete the old table?" {
		t.Fatalf("chip: %q", v.Detail)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='parked' AND stop_reason='waiting_owner' AND slot_pool IS NULL AND exit_code=0`, id); n != 1 {
		t.Fatalf("the run is not parked with its reason and no slot")
	}
	time.Sleep(time.Second)
	if v = r.view(id); v.State != "waiting_owner" || v.Node != "n3" {
		t.Fatalf("the card was routed on or woken: %+v", v)
	}
	r.waitFor("the container of the parked run to be removed", 10*time.Second, func() bool { return len(r.fl.Names()) == 0 })
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='question' AND status='open'`, id); n != 1 {
		t.Fatalf("the question is not open in the Inbox")
	}
	if n := r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND wip_held`, id); n != 1 {
		t.Fatalf("the card gave up its WIP place while it waits for the owner")
	}
}

// A question that is answered or that belongs to another run parks nothing; an exit 0 with no question and no result is still the run that said nothing.
func TestOnlyAnOpenQuestionOfThisRunParksTheCard(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		r.pool.Exec(r.ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body, options, status)
			SELECT 'ask:'||r.run_key, 'question', r.card_id, r.id, r.agent_id, 'old question', 'old question', '[]', 'resolved' FROM ao.runs r WHERE r.run_key=$1`, s.RunKey)
		return fakes.Behaviour{After: 50 * time.Millisecond}
	}
	id := r.card("demo", "answered")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 10*time.Second)
	if !strings.Contains(v.Detail, "without a typed result") {
		t.Fatalf("%+v", v)
	}
}

// The janitor never touches the container of a live run; once the run has ended the container is the janitor's (a crash between the commit and the removal left it).
func TestTheJanitorLeavesALiveRunsContainerAndListsAnEndedOnes(t *testing.T) {
	r := newRig(t, engine.Config{JanitorEvery: time.Hour})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	id := r.card("demo", "live")
	r.move(id, "build")
	r.waitState(id, "running", 10*time.Second)
	acts, err := r.eng.Janitor(r.ctx, true)
	if err != nil || len(acts) != 0 {
		t.Fatalf("the janitor would remove the container of a live run: %+v %v", acts, err)
	}
	r.pool.Exec(r.ctx, `UPDATE ao.runs SET status='failed', fail_tag='INFRA', reason='x', slot_pool=NULL WHERE card_id=$1`, id)
	acts, err = r.eng.Janitor(r.ctx, true)
	if err != nil || len(acts) != 1 || acts[0].Stop || !strings.Contains(acts[0].Why, "its run is failed") {
		t.Fatalf("an ended run's container: %+v %v", acts, err)
	}
}

// N1 (targeted check of the gate fix round): the owner's answer belongs to the agent's SESSION, not to "the run before". One session spans several runs; the answer is delivered
// by the first run of the session that actually starts after it was given. A run that ended before its container started (an environment problem) delivered nothing, so the next one
// carries the answer; a run that did start delivered it, so no later run repeats it; and a card that was placed again is another visit, which the old answer is not for.
func askingRig(t *testing.T, later ...fakes.Behaviour) (*rig, *scriptedReadiness, func() []string) {
	t.Helper()
	sr := &scriptedReadiness{rep: okReport()}
	r := newRig(t, engine.Config{ReadyRetry: 300 * time.Millisecond}, func(d *engine.Deps) { d.Ready = sr })
	var mu sync.Mutex
	var wakes []string
	asked := false
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		mu.Lock()
		wakes = append(wakes, s.Verb+":"+s.Message)
		first := !asked
		asked = true
		n := len(wakes) - 2 // 0 for the wake that carries the answer
		mu.Unlock()
		if first {
			r.pool.Exec(r.ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body, options)
				SELECT 'ask:'||r.run_key, 'question', r.card_id, r.id, r.agent_id, 'Which colour?', 'Which colour?', '["red","blue"]' FROM ao.runs r WHERE r.run_key=$1`, s.RunKey)
			return fakes.Behaviour{After: 50 * time.Millisecond}
		}
		if n >= 0 && n < len(later) {
			return later[n]
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	return r, sr, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string{}, wakes...) }
}

func TestAnAnswerSurvivesARunThatNeverStarted(t *testing.T) {
	r, sr, wakes := askingRig(t)
	id := r.card("demo", "answer survives")
	r.move(id, "build")
	r.waitState(id, "waiting_owner", 10*time.Second)
	item := r.count(`SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='question' AND status='open'`, id)
	sr.set(problem(ready.Environment, "squid_down", "The egress proxy is down. The run is asked again by itself.", "", 0), nil)
	if _, err := r.cmd(contract.Command{Kind: "answer", Card: id, Item: int64(item), Option: "blue"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='failed' AND fail_tag='INFRA' AND started_at IS NULL`, id) < 2 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond) // two runs ended before any container: the answer has been through a failed start more than once
	}
	sr.set(okReport(), nil)
	r.waitState(id, "waiting_gate", 15*time.Second)
	w := wakes()
	if len(w) != 2 || w[0] != "start:" || w[1] != "deliver:blue" {
		t.Fatalf("the run that started after the failed ones must carry the answer: %v", w)
	}
}

func TestAnAnswerIsDeliveredOnceAndOnlyToItsOwnVisit(t *testing.T) {
	r, sr, wakes := askingRig(t)
	id := r.card("demo", "answer once")
	r.move(id, "build")
	r.waitState(id, "waiting_owner", 10*time.Second)
	item := r.count(`SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='question' AND status='open'`, id)
	sr.set(problem(ready.Environment, "squid_down", "The egress proxy is down. The run is asked again by itself.", "", 0), nil)
	if _, err := r.cmd(contract.Command{Kind: "answer", Card: id, Item: int64(item), Option: "blue"}); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_infra", 10*time.Second)
	// the owner moves the card to the Backlog and places it again before any container ran with the answer: another placement, another visit
	if err := r.move(id, "backlog"); err != nil {
		t.Fatal(err)
	}
	sr.set(okReport(), nil)
	if err := r.move(id, "build"); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 15*time.Second)
	w := wakes()
	if len(w) != 2 || w[1] != "deliver:" {
		t.Fatalf("an answer given in an earlier placement must not be handed to a later one: %v", w)
	}
}

// A run that started with the answer delivered it: when it dies of an infrastructure failure and the engine retries, the session continues WITHOUT the answer being said again.
func TestARetryAfterTheAnswerDoesNotSayItAgain(t *testing.T) {
	r, _, wakes := askingRig(t, fakes.Behaviour{After: 50 * time.Millisecond, Exit: 137}) // the wake with the answer is killed from outside
	id := r.card("demo", "answer once, retry")
	r.move(id, "build")
	r.waitState(id, "waiting_owner", 10*time.Second)
	item := r.count(`SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='question' AND status='open'`, id)
	if _, err := r.cmd(contract.Command{Kind: "answer", Card: id, Item: int64(item), Option: "blue"}); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 15*time.Second)
	w := wakes()
	if len(w) != 3 || w[1] != "deliver:blue" || w[2] != "deliver:" {
		t.Fatalf("the answer is carried by the run that started with it, and by no other: %v", w)
	}
}

// N2: the janitor runs unattended (a loop, and a timer after a command), so a launcher that panics in its inventory ends one pass, never the process (G2, the one guard).
func TestAJanitorPassThatPanicsDoesNotTakeTheProcessDown(t *testing.T) {
	r := newRig(t, engine.Config{JanitorEvery: 100 * time.Millisecond})
	var calls atomic.Int32
	r.fl.InventoryHook = func(context.Context) error {
		calls.Add(1)
		panic("podman went away in a way nobody foresaw")
	}
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 3 && time.Now().Before(deadline) { // three passes: the loop is still alive after the first panic
		time.Sleep(50 * time.Millisecond)
	}
	if calls.Load() < 3 {
		t.Fatalf("the janitor stopped after %d passes", calls.Load())
	}
	if h := r.eng.Health(r.ctx); !strings.Contains(h.LastError, "janitor") {
		t.Fatalf("the panic must be said in the engine's last error: %+v", h)
	}
}

// E8 (design 5.5, M5.2): a run that ends its turn with no result submitted is asked ONCE, in the same session, before the card is Blocked. A real model forgets the tool now and then; the
// nudge is an event fact, not a how-to. The nudge is delivered by the first run of the session that starts after it, like the owner's answer.
func nudgeRig(t *testing.T, script func(n int, s contract.WakeSpec) fakes.Behaviour) (*rig, *scriptedReadiness, func() []string) {
	t.Helper()
	sr := &scriptedReadiness{rep: okReport()}
	r := newRig(t, engine.Config{ReadyRetry: 300 * time.Millisecond}, func(d *engine.Deps) { d.Ready = sr })
	var mu sync.Mutex
	var wakes []string
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		mu.Lock()
		wakes = append(wakes, s.Verb+":"+s.Message)
		n := len(wakes) - 1
		mu.Unlock()
		return script(n, s)
	}
	return r, sr, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string{}, wakes...) }
}

func TestARunThatSubmittedNothingIsAskedOnceAndThenTheCardGoesOn(t *testing.T) {
	r, _, wakes := nudgeRig(t, func(n int, s contract.WakeSpec) fakes.Behaviour {
		if n == 0 {
			return fakes.Behaviour{After: 50 * time.Millisecond} // exit 0, no result
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	})
	id := r.card("demo", "forgot the tool")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 15*time.Second)
	w := wakes()
	if len(w) != 2 || w[0] != "start:" || !strings.HasPrefix(w[1], "deliver:") || !strings.Contains(w[1], "submit_result") {
		t.Fatalf("the second wake continues the session and says that no result was submitted: %v", w)
	}
	if a := r.count(`SELECT attempts FROM ao.cards WHERE id=$1`, id); a != 0 {
		t.Fatalf("a nudge spends no attempt: %d", a)
	}
	if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='run.nudge'`, id); n != 1 {
		t.Fatalf("history rows of the nudge: %d", n)
	}
}

func TestARunThatSubmitsNothingEvenWhenAskedBlocksTheCardAfterOneNudge(t *testing.T) {
	r, _, wakes := nudgeRig(t, func(int, contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: 50 * time.Millisecond} })
	id := r.card("demo", "never submits")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 15*time.Second)
	if !strings.Contains(v.Detail, "without a typed result") || !strings.Contains(v.Detail, "asked once") {
		t.Fatalf("the card says what happened: %q", v.Detail)
	}
	time.Sleep(time.Second)
	if w := wakes(); len(w) != 2 {
		t.Fatalf("one nudge and no more: %v", w)
	}
}

func TestANudgeSurvivesARunThatNeverStarted(t *testing.T) {
	r, sr, wakes := nudgeRig(t, func(n int, s contract.WakeSpec) fakes.Behaviour {
		if n == 0 {
			return fakes.Behaviour{After: 50 * time.Millisecond}
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	})
	id := r.card("demo", "nudge then outage")
	r.move(id, "build")
	deadline := time.Now().Add(10 * time.Second)
	for len(wakes()) < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	sr.set(problem(ready.Environment, "squid_down", "The egress proxy is down. The run is asked again by itself.", "", 0), nil)
	for r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='failed' AND fail_tag='INFRA' AND started_at IS NULL`, id) < 2 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	sr.set(okReport(), nil)
	r.waitState(id, "waiting_gate", 15*time.Second)
	if w := wakes(); len(w) != 2 || !strings.Contains(w[1], "submit_result") {
		t.Fatalf("the run that started after the failed ones must carry the nudge: %v", w)
	}
}

// The run page counts what the run did (turns, tokens): the harness writes them in its own report, and the engine records them when the run ends. A report that lies in its types or
// sizes (a string, a number past any integer, a negative count) must neither stop the run from ending nor be stored as it is: this is a file the agent could write.
func TestTheRunsCountsComeFromTheHarnessReportAndABadReportBreaksNothing(t *testing.T) {
	r := newRig(t, engine.Config{})
	reports := []string{
		`{"turns":7,"input_tokens":1200,"output_tokens":300,"cache_tokens":900,"model_calls":5,"stop_reason":"end_turn"}`,
		`{"turns":"many","input_tokens":1e40,"output_tokens":-5,"cache_tokens":null,"model_calls":3000000000,"stop_reason":["x"]}`,
	}
	var n int32
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		i := int(atomic.AddInt32(&n, 1)) - 1
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`, Report: reports[i]}
	}
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET wip_limit=10`)
	a, b := r.card("demo", "counts"), r.card("demo", "bad counts")
	r.move(a, "build")
	r.waitState(a, "waiting_gate", 15*time.Second)
	if got := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND turns=7 AND input_tokens=1200 AND output_tokens=300 AND cache_tokens=900 AND model_calls=5 AND stop_reason='end_turn'`, a); got != 1 {
		t.Fatalf("the counts of the harness's report are on the run row: %d", got)
	}
	r.move(b, "build")
	r.waitState(b, "waiting_gate", 15*time.Second)
	if got := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='ok' AND turns=0 AND input_tokens=0 AND output_tokens=0 AND cache_tokens=0 AND model_calls=0 AND stop_reason IS NULL`, b); got != 1 {
		t.Fatalf("a report with the wrong types ends the run all the same and stores nothing from it: %d", got)
	}
}

// Run e, 4.3: the harness exits 13 after the broker refused its pass for the project's configuration (the broker's typed run.refused row). The card is Blocked at once with the refusal's own
// sentence and the page that fixes it: one run, no retry, nothing about a "harness crash".
func TestAHarnessThatExitedAfterAConfigurationRefusalBlocksTheCardWithItsFix(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		r.pool.Exec(r.ctx, `INSERT INTO ao.history(actor_id, kind, action, project_id, card_id, run_id, summary, after)
			SELECT r.agent_id, 'run', 'run.refused', r.project_id, r.card_id, r.id, 'The project declares no evidence kind. Choose one in its settings.',
			'{"code":"evidence_kind","class":"configuration","text":"The project declares no evidence kind. Choose one in its settings.","fix":{"href":"/projects/demo/settings#evidence_kind","label":"Open the settings"}}'::jsonb FROM ao.runs r WHERE r.run_key=$1`, s.RunKey)
		return fakes.Behaviour{After: 50 * time.Millisecond, Exit: 13}
	}
	id := r.card("demo", "refused")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 15*time.Second)
	if v.Tag != "INFRA" || v.Detail != "The project declares no evidence kind. Choose one in its settings." {
		t.Fatalf("%+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, id); n != 1 {
		t.Errorf("%d runs: a configuration stop is not retried", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND blocked_fix = '{"href": "/projects/demo/settings#evidence_kind", "label": "Open the settings"}'::jsonb`, id); n != 1 {
		t.Errorf("the card does not carry the fix link")
	}
}

// The chip is cut for the screen; the history row, which the next agent reads, holds the whole question.
func TestAParkedRunsHistoryHoldsTheWholeQuestion(t *testing.T) {
	r := newRig(t, engine.Config{})
	question := strings.Repeat("may I? ", 40) + "END-question"
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		r.pool.Exec(r.ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body)
			SELECT 'ask:'||r.run_key, 'question', r.card_id, r.id, r.agent_id, 'May I?', $2 FROM ao.runs r WHERE r.run_key=$1`, s.RunKey, question)
		return fakes.Behaviour{After: 50 * time.Millisecond}
	}
	id := r.card("demo", "ask-long")
	r.move(id, "build")
	r.waitState(id, "waiting_owner", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='run.parked' AND summary LIKE '%END-question'`, id); n != 1 {
		t.Fatalf("the history row of the park does not hold the whole question")
	}
}
