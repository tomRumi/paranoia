package engine_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// The container is started with no database lock held. A podman run that hangs must not hold the card's row (commands wait for it) or the slot
// counter's advisory lock (every other start waits for it, about 16 s with the 15 s transaction bound).
func TestAHangingPodmanRunBlocksNeitherCommandsNorOtherStarts(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET wip_limit=1000, max_agents=1000; UPDATE ao.settings SET value='1000' WHERE key='max_agents_global'`)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var hanging atomic.Bool
	r.fl.StartHook = func(ctx context.Context, s contract.WakeSpec) error {
		if s.CardTitle == "hang" {
			hanging.Store(true)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return ctx.Err()
		}
		return nil
	}
	hang, ok := r.card("demo", "hang"), r.card("demo", "ok")
	r.move(hang, "build")
	r.waitFor("the hanging start to be under way", 20*time.Second, func() bool { return hanging.Load() })
	r.move(ok, "build")
	t0 := time.Now()
	r.waitState(ok, "waiting_gate", 6*time.Second)
	if d := time.Since(t0); d > 4*time.Second {
		t.Errorf("a healthy card needed %s to start behind a hanging one (a busy server can cause this)", d)
	}
	t1 := time.Now()
	if err := r.move(hang, "backlog"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t1); d > 2*time.Second {
		t.Errorf("a command on the card with the hanging start waited %s for its row (a busy server can cause this)", d)
	}
}

// A container that was created and never started (podman run killed between the two) is not a running run. The engine must not wait for it until the
// deadline: it STARTS that container (never removes and makes another: a container that was only slow to start would run twice).
func TestACreatedButNeverStartedContainerIsStartedNotReplaced(t *testing.T) {
	r := newRig(t, engine.Config{TxTimeout: time.Second})
	first := true
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		if first {
			first = false
			return fakes.Behaviour{CreatedOnly: true}
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	id := r.card("demo", "created")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 15*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='ok'`, id); n != 1 {
		t.Fatalf("finished runs: %d", n)
	}
	// started AT THE LAUNCH: one run, one container (podman run cut short, then podman start). Left alone it would be flipped to running and ended later as a
	// failed run, with a second run after it (the collect-time rule is the second line of defence, tested below).
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, id); n != 1 {
		t.Fatalf("the never-started container must be replaced inside the same run: %d runs", n)
	}
}

// The same window one step later: the row says running (the start was committed) and the container is created and never started.
func TestARunningRowWithACreatedContainerIsEndedNotWaitedFor(t *testing.T) {
	r := newRig(t, engine.Config{StartGrace: 500 * time.Millisecond})
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	id := r.card("demo", "created-later")
	r.move(id, "build")
	r.waitState(id, "running", 10*time.Second)
	r.fl.MakeCreated(r.fl.Names()[0])
	r.pool.Exec(r.ctx, `UPDATE ao.runs SET started_at=now()-interval '1 minute' WHERE card_id=$1`, id)
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	r.waitState(id, "waiting_gate", 15*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='failed' AND reason LIKE '%never started%'`, id); n != 1 {
		t.Fatalf("the first run must end as failed, never started: %d", n)
	}
}
