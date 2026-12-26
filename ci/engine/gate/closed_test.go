package gate

import (
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store"
)

// PAR-41: closed subtasks. The parent is not held up by them, and the invariants hold for a parent that is Done with one closed or reopened.

type closedRig struct {
	*World
	t     *testing.T
	cards *store.Cards
}

func newClosedRig(t *testing.T) closedRig {
	w := NewWorld(t, Options{WipLimit: 1})
	return closedRig{w, t, &store.Cards{DB: w.Pool}}
}

func (r closedRig) kid(parent int64, pos int) int64 {
	r.t.Helper()
	var id int64
	if err := r.Pool.QueryRow(r.Ctx, `WITH n AS (UPDATE ao.projects SET next_card_no=next_card_no+1 WHERE slug=$1 RETURNING id, next_card_no-1 AS no)
		, c AS (INSERT INTO ao.cards(project_id,no,title,stage_key,created_by,parent_card_id,child_position) SELECT id,no,'subtask','backlog',$2,$3,$4 FROM n RETURNING id), k AS (INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) SELECT id,'A1',1,'the work is done',true,'test',now() FROM c) SELECT id FROM c`, Project, r.Owner, parent, pos).Scan(&id); err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r closedRig) key(id int64) string {
	return r.Str(`SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, id)
}

func (r closedRig) close(id int64) {
	r.t.Helper()
	if err := r.cards.Close(r.Ctx, r.key(id), "unwanted", "", "", contract.ActorID(r.Owner), "owner"); err != nil {
		r.t.Fatal(err)
	}
}

func (r closedRig) reopen(id int64) string {
	r.t.Helper()
	parent, err := r.cards.Reopen(r.Ctx, r.key(id), contract.ActorID(r.Owner), "owner")
	if err != nil {
		r.t.Fatal(err)
	}
	return parent
}

func (r closedRig) parent() int64 {
	id := r.NewCard("the parent")
	r.WalkTo(id, "n4", "waiting_gate")
	return id
}

func (r closedRig) approve(id int64) {
	r.t.Helper()
	if err := r.ApproveGate(id); err != nil {
		r.t.Fatal(err)
	}
	r.Settle()
}

func (r closedRig) requireDone(id int64, when string) {
	r.t.Helper()
	if v := r.View(id); v.State != "done" || v.Stage != "done" {
		r.t.Fatalf("%s: the parent is Done, got %s", when, v)
	}
	r.RequireHealthy(when)
}

func TestAParentWithAClosedSubtaskGoesDoneAndStaysHealthy(t *testing.T) {
	r := newClosedRig(t)
	parent := r.parent()
	open, closed := r.kid(parent, 1), r.kid(parent, 2)
	r.close(closed)
	r.approve(parent)
	r.WalkTo(open, "", "done")
	r.Settle()
	r.requireDone(parent, "one subtask closed")
	if waits := r.reopen(closed); waits != "" {
		t.Errorf("a Done parent does not wait, got %q", waits)
	}
	r.requireDone(parent, "the closed subtask reopened after the parent was Done")
}

func TestAParentWithOnlyClosedSubtasksDoesTheWorkItself(t *testing.T) {
	r := newClosedRig(t)
	parent := r.parent()
	r.close(r.kid(parent, 1))
	r.approve(parent)
	r.WalkTo(parent, "", "done")
	r.Settle()
	r.requireDone(parent, "the only subtask closed")
}

func TestASubtaskReopenedWhileItsParentWaitsIsStartedByHand(t *testing.T) {
	r := newClosedRig(t)
	parent := r.parent()
	open, closed := r.kid(parent, 1), r.kid(parent, 2)
	r.close(closed)
	r.approve(parent)
	if waits := r.reopen(closed); waits != r.key(parent) {
		t.Fatalf("Reopen names the parent that now waits, got %q", waits)
	}
	r.WalkTo(open, "", "done")
	r.Settle()
	if v := r.View(parent); v.State != "waiting_children" {
		t.Fatalf("the reopened subtask holds the parent: %s", v)
	}
	if err := r.Move(closed, "build"); err != nil {
		t.Fatal(err)
	}
	r.WalkTo(closed, "", "done")
	r.Settle()
	r.requireDone(parent, "the reopened subtask started and Done")
}

// Only closed and later-reopened subtasks are left out: one that was never closed and is not Done is still reported.
func TestAnOpenSubtaskOfADoneParentIsStillReported(t *testing.T) {
	r := newClosedRig(t)
	parent := r.parent()
	open, closed := r.kid(parent, 1), r.kid(parent, 2)
	r.close(closed)
	r.approve(parent)
	r.WalkTo(open, "", "done")
	r.Settle()
	r.requireDone(parent, "before the subtask is undone")
	r.X(`UPDATE ao.cards SET state='idle', stage_key='backlog', engine_node='', done_at=NULL WHERE id=$1`, open)
	for _, v := range r.Check() {
		if v.Invariant == "gate-needs-approval" {
			return
		}
	}
	t.Fatal("a Done parent with an open subtask that was never closed must still break gate-needs-approval")
}
