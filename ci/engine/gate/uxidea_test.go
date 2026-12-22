package gate

import (
	"testing"

	"agent_orchestrator/pkg/engine/fakes"
)

// M7.5 (T-UXIDEA, design 4.3 "UX ideas", agreement 11): the tester's idea is its own card; the card under test carries on by its verdict alone. The idea card is filed by the broker in the
// transaction that records the result (pkg/broker TestAUxIdeaInATestersResultBecomesALinkedBacklogCard), and a walled fake run of the app as deployed shows the whole of it: the card under
// test in Done, the idea card idle in the Backlog, never run (ci/features/cards/ux-idea.sh, end to end). This guard holds the engine's half: a result that carries ux_ideas is routed by pass or bug
// only. No idea row is written here: a copy of the broker's insert would drift from it.
func TestAUxIdeaDoesNotChangeWhereTheCardUnderTestGoes(t *testing.T) {
	w := NewWorld(t, Options{WipLimit: 1})
	w.CheckEvery = true
	result := func(verdict string) string {
		return `{"verdict":"` + verdict + `","summary":"fake","ruled_out":["x"],"ux_ideas":[{"title":"an idea"}]}`
	}

	// a pass with an idea: the card under test goes on to Done
	passed := w.NewCard("tested and fine")
	w.WalkTo(passed, "n13", "running")
	w.GiveEvidence(passed, EvReport)
	w.Finish(passed, fakes.Exit{Result: result("pass")})
	w.Settle()
	w.WalkTo(passed, "", "done")
	if v := w.View(passed); v.State != "done" || v.Stage != "done" {
		t.Fatalf("a pass with an idea ends in Done: %s", v)
	}

	// a bug with an idea: the card under test goes back to Build all the same
	buggy := w.NewCard("tested and broken")
	w.WalkTo(buggy, "n13", "running")
	w.GiveEvidence(buggy, EvReport)
	w.Finish(buggy, fakes.Exit{Result: result("bug")})
	w.Settle()
	if v := w.View(buggy); v.Stage != "build" || v.State != "running" {
		t.Fatalf("an idea in a failing QA hid the bug: the card did not go back to Build: %s", v)
	}
	w.RequireHealthy("after the ideas")
}
