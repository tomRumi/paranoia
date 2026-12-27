package engine_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/store/dbtest"
)

// F1 (independent review, M5.3): the work of an rw run is taken back into the project's repository as part of the run's ending, before the card moves on. These go through the engine, not
// through the store: the card, the run row and the launcher's calls, in the order they happen.

func quick() func(contract.WakeSpec) fakes.Behaviour {
	return func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
}

// The card does not leave the run's node while its work is not yet in the repository: the next agent (here the gate's reviewer) is never woken ahead of the engineer's commit.
func TestTheCardDoesNotMoveOnBeforeTheRunsWorkIsTakenBack(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = quick()
	release := make(chan struct{})
	var mu sync.Mutex
	var called []string
	r.fl.WorkBackHook = func(ctx context.Context, name string) error {
		mu.Lock()
		called = append(called, name)
		mu.Unlock()
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	id := r.card("demo", "work back first")
	r.move(id, "build")
	end := time.Now().Add(10 * time.Second)
	for time.Now().Before(end) {
		mu.Lock()
		n := len(called)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for i := 0; i < 20; i++ { // the take-back is held: the card stays at its run, however often it is looked at
		if v := r.view(id); v.State == "waiting_gate" || v.State == "blocked" || v.State == "done" {
			t.Fatalf("the card moved on while the run's work was not yet taken back: %+v", v)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND work_back_at IS NOT NULL`, id); n != 0 {
		t.Fatal("the run says its work is taken back, and it is not")
	}
	close(release)
	r.waitState(id, "waiting_gate", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='ok' AND work_back_at IS NOT NULL`, id); n != 1 {
		t.Fatalf("the finished run does not record that its work was taken back: %d", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(called) != 1 {
		t.Fatalf("the take-back was asked %d times for one run", len(called))
	}
}

// A take-back that fails is not dropped: the card is Blocked INFRA, in words, and does not go to the gate. Re-run, once the fault is gone, takes the work back and goes on.
func TestATakeBackThatFailsBlocksTheCardInWordsAndRerunGoesOn(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = quick()
	var broken sync.Mutex
	failing := true
	r.fl.WorkBackHook = func(ctx context.Context, name string) error {
		broken.Lock()
		defer broken.Unlock()
		if failing {
			return errors.New("gitsync takeback: cannot bundle card/DEMO-1")
		}
		return nil
	}
	id := r.card("demo", "work back fails")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 10*time.Second)
	if v.Tag != "INFRA" || !strings.Contains(v.Detail, "taken back") || !strings.Contains(v.Detail, "cannot bundle") {
		t.Fatalf("the card is Blocked INFRA with the reason in words: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND work_back_at IS NOT NULL`, id); n != 0 {
		t.Fatal("a run whose work was not taken back says it was")
	}
	broken.Lock()
	failing = false
	broken.Unlock()
	if _, err := r.cmd(contract.Command{Kind: "rerun", Card: id}); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='ok' AND work_back_at IS NOT NULL`, id); n != 1 {
		t.Fatalf("the run that went on records its take-back: %d", n)
	}
	if n := r.stepRuns(id); n != 1 {
		t.Fatalf("Re-run started the agent again: %d step runs", n)
	}
}

// A take-back that does not finish within the step's bound is a failed one: the same Blocked, not a card waiting for good.
func TestATakeBackThatTimesOutBlocksTheCard(t *testing.T) {
	r := newRig(t, engine.Config{TxTimeout: 1500 * time.Millisecond})
	r.fl.Script = quick()
	r.fl.WorkBackHook = func(ctx context.Context, name string) error {
		<-ctx.Done()
		return ctx.Err()
	}
	id := r.card("demo", "work back hangs")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 20*time.Second)
	if v.Tag != "INFRA" || !strings.Contains(v.Detail, "taken back") {
		t.Fatalf("%+v", v)
	}
}

type unfitErr struct{ words string }

func (e unfitErr) Error() string { return e.words }
func (e unfitErr) Unfit() bool   { return true }

// failingTakeBack makes the take-back answer what set says, for the rest of the test.
func failingTakeBack(r *rig, err error) (set func(error)) {
	var mu sync.Mutex
	r.fl.WorkBackHook = func(context.Context, string) error {
		mu.Lock()
		defer mu.Unlock()
		return err
	}
	return func(to error) {
		mu.Lock()
		defer mu.Unlock()
		err = to
	}
}

func (r *rig) rerunAfterBlock(id int64) {
	r.t.Helper()
	if _, err := r.cmd(contract.Command{Kind: "rerun", Card: id}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) stepRuns(id int64) int {
	return r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND kind='step'`, id)
}

// A fault that is still there at Re-run blocks the card again with no new run; the next Re-run takes the work back, and the run ends as it would have.
func TestARerunWhileTheFaultStaysStartsNoAgent(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = quick()
	set := failingTakeBack(r, errors.New("disk full"))
	id := r.card("demo", "fault stays")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 10*time.Second)
	if !strings.Contains(v.Detail, "no agent starts") {
		t.Fatalf("the card says what Re-run does: %q", v.Detail)
	}
	r.rerunAfterBlock(id)
	for end := time.Now().Add(10 * time.Second); r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='card.blocked'`, id) < 2; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the card did not block a second time")
		}
	}
	r.waitState(id, "blocked", 10*time.Second)
	if n := r.stepRuns(id); n != 1 {
		t.Fatalf("step runs: %d", n)
	}
	set(nil)
	r.rerunAfterBlock(id)
	r.waitState(id, "waiting_gate", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND kind='step' AND status='ok' AND fail_tag IS NULL AND reason='' AND work_back_at IS NOT NULL AND exit_code=0 AND result->>'verdict'='pass'`, id); n != 1 || r.stepRuns(id) != 1 {
		t.Fatalf("the one run ends ok with its result: %d of %d", n, r.stepRuns(id))
	}
}

// Work that cannot be taken as it is: the agent runs again, and the history (history.md and delta.md) says why.
func TestAWorkThatCannotBeTakenRunsTheAgentAgainAndSaysWhy(t *testing.T) {
	dbtest.Parallel(t)
	for name, cause := range map[string]error{"gone": unfitErr{"the agent's copy of the project is gone"}, "stray": agentLeft{}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, engine.Config{})
			r.fl.Script = quick()
			set := failingTakeBack(r, errors.New("disk full"))
			id := r.card("demo", "cannot be taken")
			r.move(id, "build")
			r.waitState(id, "blocked", 10*time.Second)
			// the first Re-run finds the work unfit; the agent's new run then ends well
			var mu sync.Mutex
			asked := 0
			set(nil)
			r.fl.WorkBackHook = func(context.Context, string) error {
				mu.Lock()
				defer mu.Unlock()
				if asked++; asked == 1 {
					return cause
				}
				return nil
			}
			r.rerunAfterBlock(id)
			r.waitState(id, "waiting_gate", 10*time.Second)
			if n := r.stepRuns(id); n != 2 {
				t.Fatalf("step runs: %d", n)
			}
			if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='run.takeback_dropped' AND summary LIKE '%`+strings.ReplaceAll(cause.Error(), "'", "''")+`%'`, id); n != 1 {
				t.Fatalf("the history does not say why the agent ran again: %d", n)
			}
		})
	}
}

type agentLeft struct{}

func (agentLeft) Error() string    { return "uncommitted changes in: notes.txt" }
func (agentLeft) AgentFault() bool { return true }

// A run with no accepted result has nothing to go on with: Re-run starts the agent, as the card says.
func TestARunWithNoAcceptedResultIsRunAgain(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Exit: 15}
	}
	set := failingTakeBack(r, errors.New("disk full"))
	id := r.card("demo", "no result")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 10*time.Second)
	if !strings.Contains(v.Detail, "starts the agent again") {
		t.Fatalf("%q", v.Detail)
	}
	r.fl.Script = quick()
	set(nil)
	r.rerunAfterBlock(id)
	r.waitState(id, "waiting_gate", 10*time.Second)
	if n := r.stepRuns(id); n != 2 {
		t.Fatalf("step runs: %d", n)
	}
}

// A run that asked the owner does not go on with its verdict: blocking the card withdrew the question, so Re-run starts the agent, which asks again, and the card waits for the owner.
func TestARerunDoesNotPassAQuestionToTheOwner(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		r.pool.Exec(r.ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body, options)
			SELECT 'ask:'||r.run_key, 'question', r.card_id, r.id, r.agent_id, 'May I?', 'May I?', '["yes","no"]' FROM ao.runs r WHERE r.run_key=$1`, s.RunKey)
		return quick()(s)
	}
	set := failingTakeBack(r, errors.New("disk full"))
	id := r.card("demo", "asked and passed")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 10*time.Second)
	if !strings.Contains(v.Detail, "starts the agent again") || !strings.Contains(v.Detail, "asked you a question") {
		t.Fatalf("the card says what Re-run does: %q", v.Detail)
	}
	set(nil)
	r.rerunAfterBlock(id)
	r.waitState(id, "waiting_owner", 10*time.Second)
	if n := r.stepRuns(id); n != 2 {
		t.Fatalf("step runs: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='question' AND status='open'`, id); n != 1 {
		t.Fatalf("open questions: %d", n)
	}
}
