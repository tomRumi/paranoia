package engine_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// A step before an outside call may use most of its own bound, and the call most of its own: the claim still holds the card, so no second worker sends the call again (PAR-22).
func sentOnceAfterASlowStep(t *testing.T, state string, hook func(*fakes.Launcher, func(context.Context) error)) {
	const tx = 8 * time.Second // the hold of a claim alone: 8 s and a pause of 2 s. The two sleeps together outlast it, and each stays 2 s inside its own bound, on a busy machine too
	var slow atomic.Bool
	var calls, tries atomic.Int32
	r := newRig(t, engine.Config{TxTimeout: tx, Workers: 2, Hooks: &engine.Hooks{At: func(_ context.Context, _ pgx.Tx, point string, c engine.CardRef) {
		if point == "begin" && c.State == state && slow.CompareAndSwap(false, true) {
			time.Sleep(5500 * time.Millisecond) // a loaded database, inside what a transition may take
		}
	}}})
	var card atomic.Int64
	done := make(chan struct{})
	hook(r.fl, func(context.Context) error {
		if calls.Add(1) > 1 {
			return nil
		}
		time.Sleep(6 * time.Second) // inside the call's own bound
		var n int32
		r.pool.QueryRow(r.ctx, `SELECT attempts FROM ao.cards WHERE id=$1`, card.Load()).Scan(&n)
		tries.Store(n)
		close(done)
		return nil
	})
	card.Store(r.card("demo", "slow"))
	r.move(card.Load(), "build")
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("the call was not made")
	}
	r.waitState(card.Load(), "waiting_gate", time.Minute)
	if !slow.Load() || calls.Load() != 1 || tries.Load() != 1 {
		t.Fatalf("slow step %v, calls %d, attempts on the card %d: want one call and one attempt", slow.Load(), calls.Load(), tries.Load())
	}
}

func TestASlowContainerStartIsSentOnce(t *testing.T) {
	sentOnceAfterASlowStep(t, "starting", func(l *fakes.Launcher, call func(context.Context) error) {
		l.PrepareHook = func(ctx context.Context, _ contract.WakeSpec) error { return call(ctx) }
	})
}

func TestASlowTakeBackIsSentOnce(t *testing.T) {
	sentOnceAfterASlowStep(t, "running", func(l *fakes.Launcher, call func(context.Context) error) {
		l.WorkBackHook = func(ctx context.Context, _ string) error { return call(ctx) }
	})
}
