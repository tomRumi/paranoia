package engine_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/engine"
)

type sweeps struct {
	mu    sync.Mutex
	cards []string
}

func (s *sweeps) fn(_ context.Context, card string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cards = append(s.cards, card)
}

func (s *sweeps) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.cards)
}

// A card is Done only when what it made is gone (owner rule 2026-11-23): the transition to Done asks the app's cleanup to sweep that card at once, not at the next turn of the cadence.
func TestACardThatReachesDoneIsSweptAtOnce(t *testing.T) {
	var s sweeps
	r := newRig(t, engine.Config{SweepEvery: time.Hour}, func(d *engine.Deps) { d.Sweep = s.fn })
	id := r.card("demo", "to done")
	var uid string
	r.pool.QueryRow(r.ctx, `SELECT uid::text FROM ao.cards WHERE id=$1`, id).Scan(&uid)
	if err := r.move(id, "build"); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 10*time.Second)
	r.approve(id)
	r.waitState(id, "done", 10*time.Second)
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until) && !slices.Contains(s.got(), uid); time.Sleep(20 * time.Millisecond) {
	}
	if !slices.Contains(s.got(), uid) {
		t.Fatalf("the card reached Done and the cleanup was not asked for it: %v", s.got())
	}
}

// The whole sweep also runs on a cadence of its own: what a crash left, a card deleted, a run that ended, all need no event.
func TestTheWholeSweepRunsOnItsCadence(t *testing.T) {
	var s sweeps
	newRig(t, engine.Config{SweepEvery: 50 * time.Millisecond}, func(d *engine.Deps) { d.Sweep = s.fn })
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until) && len(s.got()) < 2; time.Sleep(20 * time.Millisecond) {
	}
	if g := s.got(); len(g) < 2 || g[0] != "" || g[1] != "" {
		t.Fatalf("the sweep of everything (card \"\") should have run twice: %v", g)
	}
}

// A long sweep of everything (images, networks) must not hold the sweep of a card that has just reached Done.
func TestADoneSweepDoesNotWaitForTheLongOne(t *testing.T) {
	var s sweeps
	slow := func(ctx context.Context, card string) {
		s.fn(ctx, card)
		if card == "" {
			<-ctx.Done() // a sweep that takes as long as the engine runs
		}
	}
	r := newRig(t, engine.Config{SweepEvery: 50 * time.Millisecond}, func(d *engine.Deps) { d.Sweep = slow })
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until) && len(s.got()) == 0; time.Sleep(20 * time.Millisecond) {
	}
	id := r.card("demo", "to done while a sweep runs")
	var uid string
	r.pool.QueryRow(r.ctx, `SELECT uid::text FROM ao.cards WHERE id=$1`, id).Scan(&uid)
	if err := r.move(id, "build"); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 10*time.Second)
	r.approve(id)
	r.waitState(id, "done", 10*time.Second)
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until) && !slices.Contains(s.got(), uid); time.Sleep(20 * time.Millisecond) {
	}
	if !slices.Contains(s.got(), uid) {
		t.Fatalf("the Done sweep is queued behind the long sweep: %v", s.got())
	}
}
