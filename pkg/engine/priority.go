package engine

import "fmt"

// PriorityRank is the one order of a card's priority: a higher number goes first. It names the priority column unqualified, so it works on ao.cards alone or joined to
// ao.projects, which has no such column. The claim, the two places a card takes (below) and the board's Backlog all read it.
const PriorityRank = `array_position(ARRAY['low','normal','high'], priority)`

// The claim's order alone does not decide who gets a free place: four workers claim at once, and the card claimed second can reach the place first. So where a place is taken,
// under its lock, the waiting cards of a strictly higher priority are counted as if they held theirs already.

// aheadForSlot: how many agent slots of the box (box) and of c's own project (own) are spoken for by higher-priority cards that wait for one. A project keeps no more of the
// box than it has free places of its own, and a project that may not start anything keeps none.
func aheadForSlot(tx Tx, c *card) (box, own int) {
	tx.Q1(`SELECT coalesce(sum(least(n, greatest(room,0))),0), coalesce(sum(n) FILTER (WHERE project_id=$1),0)
		FROM (SELECT cards.project_id, count(*) AS n, p.max_agents - (SELECT count(*) FROM ao.runs r WHERE r.project_id=p.id AND r.slot_pool='agents' AND r.status IN ('starting','running')) AS room
			FROM ao.cards JOIN ao.projects p ON p.id=cards.project_id
			WHERE cards.state='waiting_slot' AND p.active AND p.archived_at IS NULL AND `+PriorityRank+` > (SELECT `+PriorityRank+` FROM ao.cards WHERE id=$2)
			GROUP BY cards.project_id, p.id) w`, []any{c.Project, c.ID}, &box, &own)
	return box, own
}

// aheadForWip: how many cards of c's project go before c for a work-in-progress place, and whether one of them waited for a person (wip_back). Such a card goes before every card
// that has not started, from the answer on (it is ready until its tick takes the place); among its own kind, and among the others, a higher priority goes first.
func aheadForWip(tx Tx, c *card) (n int, returning bool) {
	const back = `x.wip_back AND (x.state='waiting_wip' OR x.state='ready' AND x.restore_key IS NULL AND NOT coalesce(x.places ? 'waiting', false))`
	higher := `array_position(ARRAY['low','normal','high'], x.priority) > array_position(ARRAY['low','normal','high'], me.priority)`
	tx.Q1(`SELECT count(*), coalesce(bool_or(x.wip_back), false) FROM ao.cards x, ao.cards me WHERE me.id=$2 AND x.project_id=$1 AND x.id<>me.id AND
		CASE WHEN me.wip_back THEN `+back+` AND `+higher+` ELSE `+back+` OR x.state='waiting_wip' AND `+higher+` END`, []any{c.Project, c.ID}, &n, &returning)
	return n, returning
}

// slotWords is what a card that gets no agent slot says: the limit that is full, or, when one is free, that it is left for a higher-priority card.
func slotWords(global, maxG, proj, maxP int) string {
	use := fmt.Sprintf("%d of %d in use, project %d of %d", global, maxG, proj, maxP)
	if global < maxG && proj < maxP {
		return "Waiting: a higher-priority card goes first (" + use + ")"
	}
	return "Waiting for a free agent slot (" + use + ")"
}
