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
