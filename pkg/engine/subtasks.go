package engine

// Subtasks (design 4.7, backlog M5.2 T-WIP). A stage with waits_children (Refinement): when its gate passes, a card that has subtasks does not move on itself. It waits (waiting_children), its
// subtasks are placed in order at the stage after the gate, each keeps the parent's pinned workflow version, they queue for the WIP slot like any card (the parent never takes one), and when the
// last one is Done the parent goes straight to Done. A subtask that is Blocked keeps the parent waiting and the parent says so. A card without subtasks passes as it always did.

import (
	"fmt"
	"time"

	"agent_orchestrator/pkg/graph"
)

// holdForChildren is called when the gate n is passed and the card would enter `to`. It returns true when the card now waits for its subtasks instead.
func (e *eng) holdForChildren(tx Tx, c *card, g *graph.Graph, n *graph.Node, to string) bool {
	si, ok := g.StageByKey(g.StageOf(n.ID))
	if !ok || !si.WaitsChildren {
		return false
	}
	rows, err := tx.Query(tx.ctx, `SELECT id FROM ao.cards WHERE parent_card_id=$1 AND state='idle' AND stage_key='backlog' ORDER BY child_position, id FOR UPDATE`, c.ID)
	if err != nil {
		panic(err)
	}
	var kids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			panic(err)
		}
		kids = append(kids, id)
	}
	rows.Close()
	if len(kids) == 0 {
		var open int
		tx.Q1(`SELECT count(*) FROM ao.cards WHERE parent_card_id=$1 AND state<>'done'`, []any{c.ID}, &open)
		if open == 0 {
			return false // no subtasks (or all of them are Done already)
		}
	}
	ns, ok := g.StageByKey(g.StageOf(to))
	if !ok || ns.Node == "" {
		return false
	}
	for _, id := range kids { // in one transaction, in position order
		kid := e.loadCard(tx, id)
		e.setPlacement(tx, kid.ID, c.WFV, ns.Node, ns.Key)
		tx.X(`UPDATE ao.cards SET waiting_since=clock_timestamp() WHERE id=$1`, kid.ID) // the engine looks at cards by waiting_since: the subtasks take their turns, and the WIP slot, in their position order
		kid.Stage = ns.Key
		kid.Placement++
		e.supersedeFrom(tx, kid, g, ns.Node)
		e.hist(tx, 0, "card", "card.placed", kid, 0, "placed in "+ns.Name+" as a subtask of "+c.key())
	}
	e.hist(tx, 0, "card", "card.waits_children", c, 0, fmt.Sprintf("%s waits for %d subtask(s)", c.key(), len(kids)))
	e.wait(tx, c, "waiting_children", "Waiting for its subtasks", 30*time.Second)
	notify(tx)
	return true
}

// childrenTick looks at a card that waits for its subtasks.
func (e *eng) childrenTick(tx Tx, c *card, g *graph.Graph) error {
	var total, done, blocked int
	tx.Q1(`SELECT count(*), count(*) FILTER (WHERE state='done'), count(*) FILTER (WHERE state='blocked') FROM ao.cards WHERE parent_card_id=$1`, []any{c.ID}, &total, &done, &blocked)
	if done == total { // the last subtask is Done (or there are none left to wait for): straight to Done
		for _, s := range g.Stages() {
			if s.Kind == "done" && s.Node != "" {
				return e.enter(tx, c, g, s.Node)
			}
		}
		return fmt.Errorf("workflow has no Done stage")
	}
	detail := fmt.Sprintf("Waiting for %d of %d subtasks", total-done, total)
	if blocked > 0 {
		detail += fmt.Sprintf("; %d blocked", blocked)
	}
	e.wait(tx, c, "waiting_children", detail, 30*time.Second)
	return nil
}

// wakeParent wakes the parent of a card that just reached Done, so it looks at its subtasks now and not at the next re-check.
func (e *eng) wakeParent(tx Tx, c *card) {
	var parent int64
	tx.Q1(`SELECT coalesce(parent_card_id,0) FROM ao.cards WHERE id=$1`, []any{c.ID}, &parent)
	if parent != 0 {
		e.wakeCards(tx, `id=$1 AND state='waiting_children'`, parent)
	}
}
