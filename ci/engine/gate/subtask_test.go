package gate

import (
	"strings"
	"testing"
)

// T-WIP (design 4.7, backlog M5.2): a stage with waits_children (Refinement). When its gate passes, a card with subtasks waits for them: each child is placed in order at the stage after it,
// the children queue for the WIP slot, the parent never takes one, and when the last child is Done the parent goes straight to Done.
func TestAParentWaitsForItsChildrenInOrderAndGoesDoneAfterTheLast(t *testing.T) {
	w := NewWorld(t, Options{WipLimit: 1})
	parent := w.NewCard("the parent")
	w.WalkTo(parent, "n4", "waiting_gate") // Refinement's gate
	// the architect made two subtasks (create_card with subtask); the one made first has the later position, so the order is the position's, not the id's
	kid := func(title string, pos int) int64 {
		var id int64
		if err := w.Pool.QueryRow(w.Ctx, `WITH n AS (UPDATE ao.projects SET next_card_no=next_card_no+1 WHERE slug=$1 RETURNING id, next_card_no-1 AS no)
			, c AS (INSERT INTO ao.cards(project_id,no,title,stage_key,created_by,parent_card_id,child_position) SELECT id,no,$2,'backlog',$3,$4,$5 FROM n RETURNING id), k AS (INSERT INTO ao.card_criteria(card,id,ordinal,text,passed,set_by,set_at) SELECT id,'A1',1,'the work is done',true,'test',now() FROM c) SELECT id FROM c`, Project, title, w.Owner, parent, pos).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	second := kid("second child", 2)
	first := kid("first child", 1)
	if err := w.ApproveGate(parent); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if v := w.View(parent); v.State != "waiting_children" || v.Wip {
		t.Fatalf("a parent with subtasks waits for them and takes no WIP slot: %s", v)
	}
	if v := w.View(first); v.Stage != "build" || v.State != "running" || v.Node != "n6" {
		t.Fatalf("the first child is placed in Build and starts: %s", v)
	}
	if v := w.View(second); v.State != "waiting_wip" || !strings.Contains(v.Detail, "holds the only Build slot") {
		t.Fatalf("the second child queues for the one slot, saying who holds it: %s", v)
	}
	if got, want := w.Int(`SELECT workflow_version_id FROM ao.cards WHERE id=$1`, first), w.Int(`SELECT workflow_version_id FROM ao.cards WHERE id=$1`, parent); got != want {
		t.Fatalf("children keep their parent's pinned workflow version: %d, the parent has %d", got, want)
	}
	// a Blocked child keeps the parent waiting, and says so
	w.X(`UPDATE ao.cards SET state='blocked', blocked_tag='AGENT', state_detail='stuck' WHERE id=$1`, second)
	w.X(`UPDATE ao.cards SET due_at=now() WHERE id=$1`, parent)
	w.Settle()
	if v := w.View(parent); v.State != "waiting_children" || !strings.Contains(v.Detail, "blocked") {
		t.Fatalf("the parent says a child is blocked: %s", v)
	}
	w.X(`UPDATE ao.cards SET state='waiting_wip', blocked_tag=NULL, state_detail='' , due_at=now() WHERE id=$1`, second)
	w.WalkTo(first, "n15", "waiting_gate") // the first child waits for the owner and is set aside (PAR-320)
	w.Settle()
	if v := w.View(second); v.State != "running" {
		t.Fatalf("while the first child waits for the owner the second resumes on its own: %s", v)
	}
	if err := w.ApproveGate(first); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if v := w.View(first); v.State != "waiting_wip" {
		t.Fatalf("the approved child waits for the one slot: %s", v)
	}
	w.WalkTo(second, "n15", "waiting_gate")
	w.WalkTo(first, "", "done")
	w.Settle()
	if v := w.View(parent); v.State != "waiting_children" {
		t.Fatalf("one child is still open: %s", v)
	}
	w.WalkTo(second, "", "done")
	w.Settle()
	if v := w.View(parent); v.State != "done" || v.Stage != "done" {
		t.Fatalf("the last child is Done: the parent goes straight to Done: %s", v)
	}
	w.RequireHealthy("after the subtasks")
}

// The excuse is narrow: a card with no subtasks that is simply put in Done without its gates is still a violation of gate-needs-approval.
func TestACardWithoutSubtasksIsNotExcusedFromItsGates(t *testing.T) {
	w := NewWorld(t, Options{})
	id := w.NewCard("no children")
	w.WalkTo(id, "n4", "waiting_gate")
	w.X(`UPDATE ao.cards SET state='done', stage_key='done', engine_node='n17', state_detail='Done', done_at=now() WHERE id=$1`, id)
	found := false
	for _, v := range w.Check() {
		if v.Invariant == "gate-needs-approval" {
			found = true
		}
	}
	if !found {
		t.Fatal("a card in Done with no approvals and no subtasks must still break gate-needs-approval")
	}
	// and a card whose history says it waited, but one of whose subtasks is not Done, is not excused either
	w2 := NewWorld(t, Options{})
	p := w2.NewCard("waited")
	k := w2.NewCard("open child")
	w2.WalkTo(p, "n4", "waiting_gate")
	w2.X(`UPDATE ao.cards SET parent_card_id=$1, child_position=1 WHERE id=$2`, p, k)
	w2.X(`INSERT INTO ao.history(actor_id,kind,action,card_id,summary) SELECT (SELECT id FROM ao.actors WHERE name='system'),'card','card.waits_children',$1,'x'`, p)
	w2.X(`UPDATE ao.cards SET state='done', stage_key='done', engine_node='n17', state_detail='Done', done_at=now() WHERE id=$1`, p)
	found = false
	for _, v := range w2.Check() {
		if v.Invariant == "gate-needs-approval" {
			found = true
		}
	}
	if !found {
		t.Fatal("a parent in Done while a subtask is still open must break gate-needs-approval")
	}
}
