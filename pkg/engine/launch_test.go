package engine_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// Who owns a run and its container, and how long a claim may be held.

// The `podman run` client comes back later than the claim's old 2 s lease, on a loaded box. A second launch re-attached to the live
// container and flipped the run to running; the first launch then found the run "no longer starting" and removed the live container.
func TestASlowRunClientDoesNotCostTheLiveContainer(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 6 * time.Second, Result: `{"verdict":"pass"}`, ReturnAfter: 3 * time.Second}
	}
	id := r.card("demo", "slow client")
	r.move(id, "build")
	v := r.waitState(id, "waiting_gate", 25*time.Second)
	if strings.Contains(v.Detail, "vanished") || r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND summary LIKE '%vanished%'`, id) != 0 {
		t.Fatalf("a live container was removed: %+v", v)
	}
	for _, n := range r.fl.Names() {
		if got := r.fl.Starts(n); got != 1 {
			t.Errorf("%s was started %d times", n, got)
		}
	}
}

// The guard under the lease: whatever made a second launch possible (the adopter flips the run and the card, as its own mark does), a launch that comes back finds its run row adopted by another launch
// (status running). The container belongs to that run, so it stays.
func TestALaunchThatFindsItsRunAdoptedLeavesTheContainerAlone(t *testing.T) {
	r := newRig(t, engine.Config{TxTimeout: 2 * time.Second})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 3 * time.Second, Result: `{"verdict":"pass"}`}
	}
	var fired atomic.Bool
	r.fl.CreatedHook = func(ctx context.Context, s contract.WakeSpec) {
		if fired.CompareAndSwap(false, true) { // another launch adopts the container and writes the run as running while this start is in flight
			r.pool.Exec(context.Background(), `UPDATE ao.runs SET status='running', started_at=now() WHERE container_name=$1 AND status='starting'`, s.Name)
			r.pool.Exec(context.Background(), `UPDATE ao.cards SET state='running', attempts=0, claimed_until=NULL, due_at=now()+interval '1 second' WHERE id=(SELECT card_id FROM ao.runs WHERE container_name=$1)`, s.Name)
		}
	}
	id := r.card("demo", "adopted")
	r.move(id, "build")
	// Waits on events, not on a pause: the launch has created the container (the hook fired), and the run then ends in its own time (the container ran its 3 s and its result was read).
	// A launch that removed the adopted run's container would be seen by the launcher's own record, whenever it happened.
	r.waitFor("the launch to create its container", 20*time.Second, func() bool { return fired.Load() })
	r.waitFor("the adopted run to end or its container to be removed", 30*time.Second, func() bool {
		return len(r.fl.RemovedWhileRunning()) > 0 || r.view(id).State == "waiting_gate"
	})
	if gone := r.fl.RemovedWhileRunning(); len(gone) != 0 {
		t.Fatalf("the adopted run's container was removed by the launch that created it, while it ran: %v", gone)
	}
	r.waitState(id, "waiting_gate", 20*time.Second)
}

// The other direction: a run that ENDED while its start was in flight (cancel, move) owns nothing, and the launch that created the container removes it.
func TestALaunchThatFindsItsRunEndedRemovesTheContainer(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	var fired atomic.Bool
	r.fl.CreatedHook = func(ctx context.Context, s contract.WakeSpec) {
		if fired.CompareAndSwap(false, true) {
			r.pool.Exec(context.Background(), `UPDATE ao.runs SET status='cancelled', slot_pool=NULL, ended_at=now() WHERE container_name=$1`, s.Name)
			r.pool.Exec(context.Background(), `UPDATE ao.cards SET state='blocked', blocked_tag='OWNER', due_at=NULL WHERE id=(SELECT card_id FROM ao.runs WHERE container_name=$1)`, s.Name)
		}
	}
	id := r.card("demo", "ended")
	r.move(id, "build")
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && len(r.fl.Names()) != 0 {
		time.Sleep(100 * time.Millisecond)
	}
	if n := r.fl.Names(); len(n) != 0 {
		t.Fatalf("a container of an ended run is left behind: %v", n)
	}
}

// Every outside call has a bound. A Prepare that never returns (an unreachable registry, a stuck podman) ends at the step's bound and the card is tried again;
// before, the launch ran on the loop's own context and the worker never came back.
func TestAHungPrepareEndsAtTheBoundAndTheCardGoesOn(t *testing.T) {
	r := newRig(t, engine.Config{TxTimeout: time.Second, Workers: 1})
	var hung atomic.Bool
	r.fl.PrepareHook = func(ctx context.Context, s contract.WakeSpec) error {
		if s.CardTitle == "hang" && hung.CompareAndSwap(false, true) {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	id := r.card("demo", "hang")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 15*time.Second)
}

func TestAHungInspectEndsAtTheBoundAndTheCardGoesOn(t *testing.T) {
	r := newRig(t, engine.Config{TxTimeout: time.Second, Workers: 1})
	var hung atomic.Int32
	r.fl.InspectHook = func(ctx context.Context, name string) error {
		if hung.Add(1) == 1 {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	id := r.card("demo", "hang")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 15*time.Second)
}

// With one worker, a hung podman call must not hold up the other cards for longer than its bound. Asserted on the bound the call was given, never on how long a busy box took.
func TestAHungPodmanCallHoldsOneWorkerForTheBoundAndNoLonger(t *testing.T) {
	const bound = 2 * time.Second
	r := newRig(t, engine.Config{TxTimeout: bound, Workers: 1})
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET wip_limit=1000, max_agents=1000; UPDATE ao.settings SET value='1000' WHERE key='max_agents_global'`)
	var first atomic.Bool
	first.Store(true)
	entered := make(chan bool, 1) // the hung call's context ends within the bound
	ended := make(chan error, 1)
	r.fl.PrepareHook = func(ctx context.Context, s contract.WakeSpec) error {
		if s.CardTitle != "hang" || !first.CompareAndSwap(true, false) {
			return nil
		}
		d, ok := ctx.Deadline()
		entered <- ok && time.Until(d) <= bound
		<-ctx.Done()
		ended <- ctx.Err()
		return ctx.Err()
	}
	h := r.card("demo", "hang")
	r.move(h, "build")
	hung := time.After(time.Minute) // ends a hung test, asserts nothing
	select {
	case within := <-entered:
		if !within {
			t.Fatalf("the hung call was not given a deadline within its %s bound", bound)
		}
	case <-hung:
		t.Fatal("the worker never made the call")
	}
	ok := r.card("demo", "ok")
	r.move(ok, "build")
	select {
	case err := <-ended:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the hung call ended with %v, not at its deadline", err)
		}
	case <-hung:
		t.Fatal("the hung call never ended")
	}
	r.waitState(ok, "waiting_gate", time.Minute)
}

// The claim's lease outlasts the longest bounded step. A start that takes longer than the old 2 s lease (a stalled box) is one attempt, not three.
func TestASlowStartIsOneAttemptNotThree(t *testing.T) {
	r := newRig(t, engine.Config{})
	var entered atomic.Int32
	var first atomic.Int64 // unix nano of the first start
	r.fl.StartHook = func(ctx context.Context, s contract.WakeSpec) error {
		if entered.Add(1) == 1 {
			first.Store(time.Now().UnixNano())
		}
		select {
		case <-time.After(6 * time.Second):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	id := r.card("demo", "slow start")
	r.move(id, "build")
	r.waitFor("the first start to begin", 20*time.Second, func() bool { return entered.Load() >= 1 })
	time.Sleep(time.Until(time.Unix(0, first.Load()).Add(3500 * time.Millisecond))) // 3.5 s into the first start: past the old 2 s lease, well inside the 6 s the start takes
	if n := entered.Load(); n != 1 {
		t.Fatalf("while the first start is still within its bound, %d starts are under way: a second claim took the card", n)
	}
	v := r.waitState(id, "waiting_gate", 40*time.Second)
	if v.Tag != "" {
		t.Fatalf("%+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='engine.attempt_failed'`, id); n != 0 {
		t.Errorf("%d failed attempts were recorded for a start that only took its time", n)
	}
}

// A card whose run is written and not started yet is 'starting' (migration 0006), not 'ready', and its chip says "Starting: ..." as it always did.
func TestACardWhoseContainerIsStartingIsStarting(t *testing.T) {
	r := newRig(t, engine.Config{})
	release := make(chan struct{})
	r.fl.StartHook = func(ctx context.Context, s contract.WakeSpec) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}
	id := r.card("demo", "starting")
	r.move(id, "build")
	v := r.waitState(id, "starting", 10*time.Second)
	if !strings.HasPrefix(v.Detail, "Starting: ") {
		t.Fatalf("the chip of a starting card changed: %+v", v)
	}
	close(release)
	r.waitState(id, "waiting_gate", 15*time.Second)
}

// A podman that does not answer is not the card's fault (G5). The call may use its whole bound, and the card must still be able to write that it waits: the answer to a
// call has a bound of its own, so a hung inspect at launch ends as "podman does not answer", with no attempt burned.
func TestAHungInspectAtLaunchBurnsNoAttempt(t *testing.T) {
	r := newRig(t, engine.Config{TxTimeout: time.Second, Workers: 1})
	// The card shows "Podman does not answer" for a few seconds only, and a slow step of another kind may cost an attempt of its own: the database records what
	// the write after the HUNG inspect did to the attempts.
	if _, err := r.pool.Exec(r.ctx, `CREATE TABLE public.hung_inspect(card_id bigint, before int, after int);
		CREATE FUNCTION public.hung_inspect() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$BEGIN INSERT INTO public.hung_inspect VALUES (NEW.id, OLD.attempts, NEW.attempts); RETURN NEW; END$$;
		CREATE TRIGGER hung_inspect AFTER UPDATE ON ao.cards FOR EACH ROW WHEN (NEW.state_detail LIKE 'Podman does not answer%hung inspect%' AND NEW.state_detail IS DISTINCT FROM OLD.state_detail) EXECUTE FUNCTION public.hung_inspect()`); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	r.fl.InspectHook = func(ctx context.Context, name string) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return fmt.Errorf("test: hung inspect: %w", ctx.Err())
		}
	}
	id := r.card("demo", "hang")
	r.move(id, "build")
	r.waitFor("the card to say podman does not answer", time.Minute, func() bool { return r.count(`SELECT count(*) FROM public.hung_inspect WHERE card_id=$1`, id) > 0 })
	close(release)
	if n := r.count(`SELECT count(*) FROM public.hung_inspect WHERE card_id=$1 AND after <> before-1`, id); n != 0 {
		t.Errorf("%d times the attempt of a hung inspect was not given back", n)
	}
	r.waitState(id, "waiting_gate", time.Minute)
	if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='engine.attempt_failed' AND summary LIKE '%hung inspect%'`, id); n != 0 {
		t.Fatalf("a hung podman cost the card %d attempts", n)
	}
}

// A person's Cancel must not queue behind a slow podman. The tick of a running card used to keep the card's row for its inspect, so a Cancel pressed while podman
// was slow waited for the row until its request ended, and the person saw "Refused. context ..." (815 times in the chaos soak). No call holds a row now.
func TestACancelDoesNotWaitForAHungInspect(t *testing.T) {
	r := newRig(t, engine.Config{TxTimeout: 6 * time.Second})
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	var hang atomic.Bool
	var inspecting atomic.Bool
	r.fl.InspectHook = func(ctx context.Context, name string) error {
		if hang.Load() {
			inspecting.Store(true)
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	id := r.card("demo", "cancel behind podman")
	r.move(id, "build")
	r.waitState(id, "running", 10*time.Second)
	hang.Store(true)
	r.waitFor("a poll to be inside its inspect", 20*time.Second, func() bool { return inspecting.Load() })
	ctx, cancel := context.WithTimeout(r.ctx, 1500*time.Millisecond)
	defer cancel()
	_, err := engine.Apply(ctx, r.eng, r.pool, contract.Command{ID: "cancel-behind-podman", Kind: "cancel", Card: id, By: contract.ActorID(r.user), Role: "owner", Decider: true, Round: -1})
	if err != nil {
		t.Fatalf("the cancel waited for the hung inspect: %v", err)
	}
	r.waitState(id, "blocked", 5*time.Second)
}
