package engine

import (
	"context"
	"fmt"
)

// Tick runs ONE step in the calling goroutine: claim a card that is due, do its transition (or its launch), commit. It reports whether there was something to do.
// Run is a pool of goroutines racing each other, which is right for production and useless for a test that must replay a seed; a test that needs one fixed order
// calls Tick in a loop instead and never starts Run. It is the same code path as a worker's turn, not a second implementation.
func Tick(ctx context.Context, en Engine) (bool, error) {
	e, ok := en.(*eng)
	if !ok {
		return false, fmt.Errorf("Tick needs the tick engine")
	}
	return e.step(ctx)
}

// Sweep runs the janitor once in the calling goroutine.
func Sweep(ctx context.Context, en Engine) {
	if e, ok := en.(*eng); ok {
		e.janitorRound(ctx)
		e.bg.Wait() // the removals it started
	}
}

// Settle waits for the after-commit work (container stops and removals) that earlier ticks and commands started. A test that checks the world after a step calls it first.
func Settle(en Engine) {
	if e, ok := en.(*eng); ok {
		e.bg.Wait()
	}
}
