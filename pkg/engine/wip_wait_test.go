package engine_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/store"
)

// PAR-320: a card that waits for a person is set aside. It holds no WIP place, and when the answer comes it takes the next free one before any card that has not started.

// waitRig: one WIP place. A card titled "ask" asks the owner in its first run and, woken with the answer, works for an hour; "gate" passes and reaches the owner's gate;
// every other card works for an hour.
func waitRig(t *testing.T, cfg engine.Config) (*rig, *claimHold, func(title, priority string) int64) {
	t.Helper()
	r, h, card := priorityRig(t, cfg, 10, 1)
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		switch {
		case s.CardTitle == "gate":
			return fakes.Behaviour{After: 500 * time.Millisecond, Result: `{"verdict":"pass"}`}
		case s.CardTitle == "ask" && s.Verb == "start":
			r.pool.Exec(r.ctx, `INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body, options)
				SELECT 'ask:'||r.run_key, 'question', r.card_id, r.id, r.agent_id, 'which colour?', 'which colour?', '["green"]' FROM ao.runs r WHERE r.run_key=$1`, s.RunKey)
			return fakes.Behaviour{After: 500 * time.Millisecond}
		}
		return fakes.Behaviour{After: time.Hour}
	}
	return r, h, func(title, priority string) int64 { return card("demo", title, priority) }
}

func (r *rig) holds(card int64) bool {
	return r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND wip_held`, card) == 1
}

func (r *rig) answer(card int64) {
	r.t.Helper()
	item := r.count(`SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='question' AND status='open'`, card)
	if _, err := r.cmd(contract.Command{Kind: "answer", Card: card, Item: int64(item), Option: "green"}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) block(card int64) {
	r.t.Helper()
	if _, err := r.cmd(contract.Command{Kind: "move", Card: card, ToStage: "blocked", Reason: "stuck"}); err != nil {
		r.t.Fatal(err)
	}
}

// A1, A2: at the owner's gate, on the owner's question and in Blocked a card holds no place, and the card that waited for it starts long before its 30 s look.
func TestACardThatWaitsForAPersonHoldsNoPlace(t *testing.T) {
	for _, c := range []struct{ title, state string }{{"gate", "waiting_gate"}, {"ask", "waiting_owner"}, {"blocked", "blocked"}} {
		t.Run(c.state, func(t *testing.T) {
			r, _, card := waitRig(t, engine.Config{})
			first, next := card(c.title, "normal"), card("next", "normal")
			if err := r.move(first, "build"); err != nil {
				t.Fatal(err)
			}
			r.waitFor("the first card's run", 10*time.Second, func() bool { return r.runs(first) == 1 })
			r.start(next, "waiting_wip")
			if c.state == "blocked" {
				r.block(first)
			}
			r.waitState(first, c.state, 10*time.Second)
			r.waitState(next, "running", 5*time.Second)
			if r.holds(first) {
				t.Fatal("the card that waits for a person holds a WIP place")
			}
		})
	}
}

// A3: the answered card says it waits, gets the next free place before a high card that never started, also when that one looks first.
func TestAnAnsweredCardTakesTheNextFreePlace(t *testing.T) {
	r, hold, card := waitRig(t, engine.Config{})
	asked := card("ask", "low")
	r.start(asked, "waiting_owner")
	working := card("working", "normal")
	r.start(working, "running")
	urgent := card("urgent", "high")
	r.start(urgent, "waiting_wip")
	r.answer(asked)
	v := r.waitState(asked, "waiting_wip", 10*time.Second)
	if !strings.HasSuffix(v.Detail, "holds the only Build slot") {
		t.Fatalf("chip: %q", v.Detail)
	}
	hold.arm(r.lookedAt(urgent, "waited for a person"), asked)
	r.park(working)
	r.waitState(asked, "running", 10*time.Second)
	if v := r.view(urgent); v.State != "waiting_wip" || r.runs(urgent) != 0 {
		t.Fatalf("the card that never started must wait: %+v", v)
	}
}

// A3: with a place free the answered card starts at once.
func TestAnAnsweredCardStartsWhenAPlaceIsFree(t *testing.T) {
	r, _, card := waitRig(t, engine.Config{})
	asked := card("ask", "normal")
	r.start(asked, "waiting_owner")
	r.answer(asked)
	r.waitState(asked, "running", 5*time.Second)
	if !r.holds(asked) {
		t.Fatal("the card works without a place")
	}
}

// A4: two answers at once, one place. The first to count is held with its number in hand while the other looks.
func TestTwoAnswersAtOnceTakeOnePlace(t *testing.T) {
	var armed atomic.Bool
	release := make(chan struct{})
	cfg := engine.Config{Hooks: &engine.Hooks{At: func(_ context.Context, _ pgx.Tx, point string, _ engine.CardRef) {
		if point == "wip_counted" && armed.Load() {
			select {
			case <-release:
			case <-time.After(500 * time.Millisecond):
			}
		}
	}}}
	r, _, card := waitRig(t, cfg)
	a := card("ask", "normal")
	r.start(a, "waiting_owner")
	b := card("ask", "normal")
	r.start(b, "waiting_owner")
	armed.Store(true)
	defer close(release)
	r.answer(a)
	r.answer(b)
	r.waitFor("one card to work and the other to wait", 15*time.Second, func() bool {
		if n := r.count(`SELECT count(*) FROM ao.cards WHERE wip_held`); n > 1 {
			t.Fatalf("%d cards hold the only place", n)
		}
		return r.count(`SELECT count(*) FROM ao.cards WHERE id IN ($1,$2) AND state='running' AND wip_held`, a, b) == 1 &&
			r.count(`SELECT count(*) FROM ao.cards WHERE id IN ($1,$2) AND state='waiting_wip' AND NOT wip_held`, a, b) == 1
	})
}

// restart is a second engine on the same database, as after an update.
func (r *rig) restart() {
	r.t.Helper()
	eng, err := engine.New(r.pool, engine.Deps{Launcher: r.fl, Evidence: evidence.Checker{}, Notify: store.Notifier{}}, engine.Config{Safety: 100 * time.Millisecond, RunPoll: 100 * time.Millisecond})
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	go func() { eng.Run(ctx); close(done) }()
	r.t.Cleanup(func() { cancel(); <-done })
}

// A6: a card that was parked by the version before holds its place; the engine that starts gives it back.
func TestAStartingEngineTakesThePlaceOfAWaitingCard(t *testing.T) {
	r, _, card := waitRig(t, engine.Config{})
	old, next := card("gate", "normal"), card("next", "normal")
	r.start(old, "waiting_gate")
	r.exec(`UPDATE ao.cards SET wip_held=true WHERE id=$1`, old)
	r.start(next, "waiting_wip")
	r.restart()
	r.waitState(next, "running", 10*time.Second)
	if r.holds(old) || r.view(old).State != "waiting_gate" {
		t.Fatalf("the waiting card: holds %v, %+v", r.holds(old), r.view(old))
	}
}
