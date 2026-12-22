package engine_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// The stage changes with the position. A QA bug takes the card back to Build; in the commit that moves it the card is IN Build, so a card Blocked in that
// instant can only return to Build (never to QA without Build rework).
func TestAfterAQABugTheCardIsInBuildAtOnce(t *testing.T) {
	var r *rig
	hold := make(chan struct{})
	reached := make(chan struct{}, 1)
	var armed atomic.Bool
	cfg := engine.Config{Workers: 1, Hooks: &engine.Hooks{At: func(ctx context.Context, tx pgx.Tx, point string, c engine.CardRef) {
		if point == "after_commit" && c.Node == "n2" && c.State == "ready" && armed.CompareAndSwap(true, false) { // the commit that took the bug edge back to the Build stage node
			reached <- struct{}{}
			<-hold
		}
	}}}
	r = newRig(t, cfg)
	n := 0
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		v := "pass"
		if s.Node == "n6" {
			if n++; n == 1 {
				v = "bug"
			}
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: fmt.Sprintf(`{"verdict":%q}`, v)}
	}
	id := r.card("demo", "lag")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 10*time.Second)
	armed.Store(true)
	r.approve(id)
	select {
	case <-reached:
	case <-time.After(15 * time.Second):
		t.Fatal("the QA bug never took the card back to Build")
	}
	defer close(hold)
	if v := r.view(id); v.Stage != "build" || v.Node != "n2" {
		t.Fatalf("right after the bug edge the card is at %s in stage %q, it must already be in build", v.Node, v.Stage)
	}
	// Blocked in that instant, it comes back to Build only; QA without Build rework is refused
	if _, err := r.cmd(contract.Command{Kind: "move", Card: id, ToStage: "blocked", Reason: "parked"}); err != nil {
		t.Fatal(err)
	}
	if err := r.move(id, "qa"); err == nil {
		t.Fatal("Blocked -> QA accepted for a card that was on its way back to Build")
	}
}
