package gate

import "testing"

// Owner, 2026-11-10: every gate passed on a site whose frontend did not work. The product asks the connector's `health` verb before and after a change and compares (the guard,
// pkg/connector/guard.go: the ONE place); a publish that leaves the target broken asks the owner restore or keep at once (publish_broken_test.go, through the real guard). A healthy
// target goes through to Done. The engine knows no website: the seed's fake connector plays any target.
func runToTheEnd(t *testing.T, w *World, id int64) View {
	t.Helper()
	for i := 0; i < 60; i++ {
		w.Settle()
		v := w.View(id)
		switch {
		case v.State == "done" || v.State == "blocked":
			return v
		case v.State == "running":
			w.FinishGolden(id)
		case v.State == "waiting_gate":
			if err := w.ApproveGate(id); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Fatalf("the card did not settle: %s", w.View(id))
	return View{}
}

func TestAPublishedChangeOnAHealthyTargetGoesToDone(t *testing.T) {
	w := NewWorld(t, Options{Guard: map[string]any{"health": "ok"}})
	id := atTheGate(t, w, "publish on a healthy target")
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	if v := runToTheEnd(t, w, id); v.State != "done" {
		t.Fatalf("a healthy site must go through to Done: %s", v)
	}
}
