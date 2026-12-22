package gate

import (
	"context"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
)

// One container at a time for one card's work (design 6.1: /work and /state are the agent's for the whole card; fresh-eyes attack 3). A Re-run right after a cancel that landed in
// the middle of a slow start used to give the card a second container while the first run's start was still on its way: both wrote the same files for 5 to 30 seconds.

func cancelled(w *World, id int64) {
	w.T.Helper()
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "cancel", Card: id}); err != nil {
		w.T.Fatal(err)
	}
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "rerun", Card: id, Node: "n3"}); err != nil {
		w.T.Fatal(err)
	}
}

// The first run's start is in flight (podman run has not come back) when the owner cancels and presses Re-run. The new run must not start a container while the old start may still
// create one; when the old start does come back its container is removed, and only then does the new run start.
func TestAReRunWaitsForTheCancelledRunsStartInFlight(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("slow start")
	if err := w.Move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4 && w.RunOf(id) == ""; i++ {
		engine.Tick(w.Ctx, w.Eng)
	}
	first := w.RunOf(id)
	if first == "" {
		t.Fatal("no run row was written")
	}
	inFlight, release := make(chan struct{}), make(chan struct{})
	var once, relOnce sync.Once
	letGo := func() { relOnce.Do(func() { close(release) }) }
	defer letGo() // a failed assertion must not leave the stuck start behind
	var mu sync.Mutex
	overlap, calls := "", 0
	w.FL.StartHook = func(ctx context.Context, s contract.WakeSpec) error {
		mu.Lock()
		calls++
		mu.Unlock()
		if s.Name == first {
			once.Do(func() { close(inFlight) })
			<-release
		}
		return nil
	}
	w.FL.CreatedHook = func(ctx context.Context, s contract.WakeSpec) { // a container has just come into being: is it alone?
		if names := w.FL.Names(); len(names) > 1 {
			mu.Lock()
			overlap = "two containers of one card at once: " + names[0] + " and " + names[1]
			mu.Unlock()
		}
	}
	tickDone := make(chan struct{})
	go func() { defer close(tickDone); engine.Tick(w.Ctx, w.Eng) }() // the launch of the first run, stuck inside podman run
	<-inFlight
	cancelled(w, id)
	w.Drain() // the new run is written and its launch looks at the card
	mu.Lock()
	n := calls
	mu.Unlock()
	if n != 1 {
		t.Fatalf("a second start was made while the first start was still in flight (%d calls to start)", n)
	}
	letGo()
	<-tickDone
	engine.Settle(w.Eng)
	if names := w.FL.Names(); len(names) != 0 {
		t.Fatalf("the cancelled run's container must be gone once its start came back: %v", names)
	}
	w.Advance(30 * time.Second) // the start can no longer be in flight
	w.Settle()
	mu.Lock()
	defer mu.Unlock()
	if overlap != "" {
		t.Fatal(overlap)
	}
	if v := w.View(id); v.State != "running" || len(w.FL.Names()) != 1 {
		t.Fatalf("the re-run must run, alone: %s, containers %v", v, w.FL.Names())
	}
}

// The first run's container is still there (its removal failed: podman hung; the janitor has not come yet) when the Re-run starts the new one. It goes first.
func TestAReRunRemovesTheEndedRunsContainerBeforeItStarts(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("leftover")
	w.WalkTo(id, "n3", "running")
	first := w.RunOf(id)
	w.FL.StartHook = func(ctx context.Context, s contract.WakeSpec) error {
		if s.Name != first && w.FL.Exists(first) {
			t.Errorf("the new run's container was started while the cancelled run's container %s still exists", first)
		}
		return nil
	}
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "cancel", Card: id}); err != nil {
		t.Fatal(err)
	}
	w.FL.Start(w.Ctx, contract.WakeSpec{Name: first, RunKey: w.Str(`SELECT run_key FROM ao.runs WHERE container_name=$1`, first)}) // the removal did not happen
	if !w.FL.Exists(first) {
		t.Fatal("the test could not put the leftover container back")
	}
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "rerun", Card: id, Node: "n3"}); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if v := w.View(id); v.State != "running" || w.FL.Exists(first) || len(w.FL.Names()) != 1 {
		t.Fatalf("the leftover container must have been removed and the new run must run: %s, containers %v", v, w.FL.Names())
	}
}
