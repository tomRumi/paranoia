package engine

import (
	"context"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// A container that belongs to no committed run is only an orphan when it is old: a young one is a transition in flight.
func TestJanitorLeavesYoungUnknownContainersAndRemovesOldOnes(t *testing.T) {
	dbtest.Parallel(t)
	dsn := dbtest.New(t)
	ctx := context.Background()
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	fl := fakes.New()
	en, err := New(pool, Deps{Launcher: fl, Notify: store.Notifier{}}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"ao-young", "ao-old"} {
		fl.Start(ctx, contract.WakeSpec{Name: n, RunKey: n})
	}
	fl.Age("ao-old", time.Hour)
	en.Janitor(ctx, false)
	got := map[string]bool{}
	for _, n := range fl.Names() {
		got[n] = true
	}
	if !got["ao-young"] {
		t.Fatal("the young unknown container was removed: a transition in flight would lose its container")
	}
	if got["ao-old"] {
		t.Fatal("the old unknown container was not removed")
	}
}

// The dry run says what the janitor would do and does none of it, with the same rule: the containers a real run would remove are the ones it lists, and nothing is removed.
func TestJanitorDryRunListsWhatTheLoopWouldRemoveAndRemovesNothing(t *testing.T) {
	dbtest.Parallel(t)
	dsn := dbtest.New(t)
	ctx := context.Background()
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	fl := fakes.New()
	en, err := New(pool, Deps{Launcher: fl, Notify: store.Notifier{}}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"ao-young", "ao-old"} {
		fl.Start(ctx, contract.WakeSpec{Name: n, RunKey: n})
	}
	fl.Age("ao-old", time.Hour)
	acts, err := en.Janitor(ctx, true)
	if err != nil || len(acts) != 1 || acts[0].Container != "ao-old" || !acts[0].Stop || acts[0].Why == "" {
		t.Fatalf("dry run: %+v %v, want only the old orphan, with its reason", acts, err)
	}
	if len(fl.Names()) != 2 {
		t.Fatalf("a dry run removed something: %v", fl.Names())
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='janitor.unknown_container'`).Scan(&n)
	if n != 0 {
		t.Fatalf("a dry run wrote %d history rows", n)
	}
	real, _ := en.Janitor(ctx, false)
	if len(real) != 1 || real[0] != acts[0] || len(fl.Names()) != 1 {
		t.Fatalf("the real run did not do what the dry run said: %+v, left %v", real, fl.Names())
	}
}
