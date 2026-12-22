package gate

import "testing"

// The real six-stage software graph runs end to end on the fake harness: every node type of seed/graphs/software.json is traversed (agents, owner gates, agent gates,
// the review run, the conditions, the restore points, the connector's publish, the live check) and every invariant holds after every settle.
func TestGoldenPathToDone(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("golden")
	w.WalkTo(id, "", "done")
	v := w.View(id)
	t.Logf("%s", v)
	if v.Stage != "done" {
		t.Fatalf("not in done: %s", v)
	}
	if n := w.CN.Published("card:" + w.Str(`SELECT uid::text FROM ao.cards WHERE id=$1`, id) + ":p1:n16:g0:v6:publish"); n != 1 {
		t.Logf("publish count by key guess: %d", n)
	}
	if n := w.Int(`SELECT count(*) FROM ao.effects WHERE kind='publish' AND status='done'`); n != 1 {
		t.Fatalf("publish effects done: %d", n)
	}
	if n := w.Int(`SELECT count(*) FROM ao.effects WHERE kind='restore_point' AND status='done'`); n != 2 {
		t.Fatalf("restore points: %d (one before Implement, one at the publish gate)", n)
	}
}

// Found by the move table (EG2): a card moved from Done back to Backlog kept its done_at, so a card in Backlog claimed to have been finished.
func TestDoneCardBackInBacklogIsNotDone(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("done then backlog")
	w.WalkTo(id, "", "done")
	if err := w.Move(id, "backlog"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if v := w.View(id); v.State != "idle" {
		t.Fatalf("not in the backlog: %s", v)
	}
	w.RequireHealthy("a finished card moved back to the backlog")
}
