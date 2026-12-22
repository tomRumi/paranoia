package engine

import (
	"context"
	"time"
)

// sweepBound is how long one sweep may take: it removes directories, networks and images, none of which a card waits for.
const sweepBound = 3 * time.Minute

// sweep asks the app's cleanup (Deps.Sweep) to run, for everything (card "") or for one card that has just reached Done. The sweeps of everything run one at a time, and the sweeps of
// cards run one at a time among themselves, but a card's sweep never waits for the long sweep of everything (images, networks): the two touch the same directories only by removing, and
// what one has removed already the other skips (launcher.toTrash, os.RemoveAll).
func (e *eng) sweep(ctx context.Context, card string) {
	if e.d.Sweep == nil {
		return
	}
	mu := &e.smu
	if card != "" {
		mu = &e.cmu
	}
	mu.Lock()
	defer mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, sweepBound)
	defer cancel()
	if err := guard(func() error { e.d.Sweep(cctx, card); return nil }); err != nil { // a panic ends this sweep only (G2)
		e.lastErr.Store("sweep: " + err.Error())
	}
}

// sweepLoop is the cadence of the sweep of everything: what a crash, a deleted card or an ended run left needs no event to be found.
func (e *eng) sweepLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(e.cfg.SweepEvery):
		}
		e.sweep(ctx, "")
	}
}

// sweepDone is registered after the commit of the transition that made a card Done: its leftovers go now, not at the next turn of the cadence.
func (e *eng) sweepDone(uid string) func() {
	return func() { e.sweep(context.Background(), uid) }
}
