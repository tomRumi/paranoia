package gate

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store/dbtest"
)

// Found by the independent check of the second fix round (slice1b-check, finding 1): podman trouble destroyed healthy runs. An answer from `podman inspect` that is not an
// authoritative "this container does not exist" is NOT proof of anything: the container is left alone, no attempt of the card is burned, the card says why it waits, and it comes
// back by itself when podman answers again (design 4.5 / G3: "Only 'no such container' counts as missing; any other inspect failure is retried").

type podmanTrouble struct {
	mode atomic.Value // "", "error", "hang"
}

func (p *podmanTrouble) hook(ctx context.Context, name string) error {
	switch m, _ := p.mode.Load().(string); m {
	case "error":
		return errors.New("podman inspect: exit status 125: Error: unable to connect to the podman socket")
	case "hang":
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func runningCards(t *testing.T, w *World, n int) []int64 {
	var ids []int64
	for i := 0; i < n; i++ {
		id := w.NewCard(fmt.Sprintf("trouble-%d", i))
		w.WalkTo(id, "n3", "running")
		ids = append(ids, id)
	}
	return ids
}

func TestPodmanTroubleLeavesHealthyRunsAlone(t *testing.T) {
	dbtest.Parallel(t)
	for _, mode := range []string{"error", "hang"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			w := NewWorld(t, Options{WipLimit: 20, MaxAgents: 20})
			w.Cfg.TxTimeout = 2 * time.Second
			w.Restart()
			w.CheckEvery = true
			var p podmanTrouble
			w.FL.InspectHook = p.hook
			ids := runningCards(t, w, 4)
			names := map[int64]string{}
			for _, id := range ids {
				names[id] = w.RunOf(id)
			}
			p.mode.Store(mode)
			// minutes of trouble: every poll of every card meets it, many times over
			rounds := 12
			if mode == "hang" {
				rounds = 4
			}
			for round := 0; round < rounds; round++ {
				for _, id := range ids {
					w.Poll(id)
				}
				w.Drain()
				w.Advance(40 * time.Second)
			}
			for _, id := range ids {
				v := w.View(id)
				if v.State != "running" || v.Attempts > 1 {
					t.Fatalf("podman trouble (%s) for minutes: the healthy run of card %d was not left alone: %s", mode, id, v)
				}
				if !w.FL.Exists(names[id]) {
					t.Fatalf("the container %s was removed during podman trouble", names[id])
				}
				if w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='engine.attempt_failed'`, id) != 0 {
					t.Fatalf("card %d burned attempts on a podman it could not ask", id)
				}
				if d := w.View(id).Detail; d == "" || d == "Running: architect - Write scope" {
					t.Fatalf("card %d says nothing about the trouble: %q", id, d)
				}
			}
			engineSweep(w)
			for _, id := range ids {
				if !w.FL.Exists(names[id]) {
					t.Fatalf("the janitor removed the live container %s", names[id])
				}
			}
			// podman answers again: the cards come back by themselves, and the runs finish
			p.mode.Store("")
			for _, id := range ids {
				w.FinishGolden(id)
			}
			w.Settle()
			for _, id := range ids {
				if v := w.View(id); v.State != "waiting_gate" || v.Node != "n4" {
					t.Fatalf("after podman came back card %d is %s, it should have reached the refinement gate", id, v)
				}
			}
			w.RequireHealthy("after podman trouble")
		})
	}
}

// At the launch the same: not knowing whether the container exists is not a reason to start another one, nor to burn attempts.
func TestPodmanTroubleAtLaunchWaitsAndStartsOnce(t *testing.T) {
	w := NewWorld(t, Options{})
	w.Cfg.TxTimeout = 2 * time.Second
	w.Restart()
	var p podmanTrouble
	w.FL.InspectHook = p.hook
	p.mode.Store("error")
	id := w.NewCard("launch trouble")
	if err := w.Move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 10; round++ {
		w.Drain()
		w.Advance(20 * time.Second)
	}
	v := w.View(id)
	if v.State == "blocked" || w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='engine.attempt_failed'`, id) != 0 {
		t.Fatalf("a launch that could not ask podman burned the card: %s", v)
	}
	if n := w.FL.TotalStarts(); n != 0 {
		t.Fatalf("started %d containers without knowing whether one existed", n)
	}
	p.mode.Store("")
	w.Settle()
	if v := w.View(id); v.State != "running" || w.FL.TotalStarts() != 1 {
		t.Fatalf("after podman came back: %s, %d starts", v, w.FL.TotalStarts())
	}
}

var _ = contract.Command{}
