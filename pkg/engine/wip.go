package engine

// The work-in-progress places (design 4.7, PAR-320). The limit counts cards that are worked on: a card that waits for a person (parkedStates) is set aside and holds none. After the
// answer it takes the next free one before every card that has not started (ao.cards.wip_back). A gate an agent decides, CI, an agent slot and the turn to publish keep the place.

import (
	"context"
	"fmt"
	"slices"
	"time"

	"agent_orchestrator/pkg/graph"
)

// limited: the stage has a work-in-progress limit.
func limited(g *graph.Graph, stage string) bool {
	return slices.ContainsFunc(g.Stages(), func(s graph.StageInfo) bool { return s.WIP && s.Key == stage })
}

// setAside is what every writer of a parkedStates state calls: the card gives its place back, and the cards that waited for it, or for what it changes, look again.
func (e *eng) setAside(tx Tx, c *card) {
	tx.X(`UPDATE ao.cards SET wip_back = wip_back OR wip_held, wip_held=false WHERE id=$1`, c.ID)
	c.WipHeld = false
	e.wakeWip(tx, c.Project)
	e.wakePlaces(tx, c.Project)
}

// leaveWip: the card is past the stages with a limit, or in one without: it holds no place and none is kept for it.
func (e *eng) leaveWip(tx Tx, c *card) {
	tag, err := tx.Exec(tx.ctx, `UPDATE ao.cards SET wip_held=false, wip_back=false WHERE id=$1 AND (wip_held OR wip_back)`, c.ID)
	if err != nil {
		panic(err)
	}
	c.WipHeld = false
	if tag.RowsAffected() > 0 {
		e.wakeWip(tx, c.Project)
	}
}

// takeStagePlace is the first thing of every tick that works at a node: in a stage with a limit the card takes a place, or waits for one (false).
func (e *eng) takeStagePlace(tx Tx, c *card, g *graph.Graph, n *graph.Node) bool {
	if c.WipHeld {
		return true
	}
	for _, st := range g.Stages() {
		if st.WIP && st.Key == g.StageOf(n.ID) && !e.takeWip(tx, c, st.Name, n.Type == graph.Checks) {
			return false
		}
	}
	return true
}

// takeWip takes the project's work-in-progress place for a card in a WIP stage; false means the card waits for one. A card that holds it keeps it. A card that waited for the place
// is ready again, except on a Checks step (checks): there the database would withdraw the other checks' open questions, and its tick writes the state itself.
func (e *eng) takeWip(tx Tx, c *card, stage string, checks bool) bool {
	if c.WipHeld {
		return true
	}
	var limit int
	tx.Q1(`SELECT wip_limit FROM ao.projects WHERE id=$1 FOR UPDATE`, []any{c.Project}, &limit) // the lock makes the count safe
	var held int
	var holder string
	tx.Q1(`SELECT count(*), coalesce(min(p.prefix||'-'||x.no),'') FROM ao.cards x JOIN ao.projects p ON p.id=x.project_id WHERE x.project_id=$1 AND x.wip_held`, []any{c.Project}, &held, &holder)
	e.hook(tx.ctx, tx, "wip_counted", c) // after the count (as the name says, and as slots_counted does): a test holds a card here, with the number it read in hand
	ahead, returning := aheadForWip(tx, c)
	if held+ahead >= limit {
		who := holder + " holds the only " + stage + " slot"
		if limit > 1 {
			who = fmt.Sprintf("all %d %s slots are held", limit, stage)
		}
		if held < limit {
			who = "a higher-priority card goes first for the " + stage + " slot"
			if returning {
				who = "a card that waited for a person goes first for the " + stage + " slot"
			}
		}
		e.wait(tx, c, "waiting_wip", "Waiting: "+who, 30*time.Second)
		return false
	}
	if c.State == "waiting_wip" && !checks {
		tx.X(`UPDATE ao.cards SET state='ready', state_detail='', waiting_since=NULL WHERE id=$1`, c.ID)
		c.State = "ready"
	}
	tx.X(`UPDATE ao.cards SET wip_held=true, wip_back=false WHERE id=$1`, c.ID)
	c.WipHeld = true
	return true
}

// wakeWip makes the cards waiting for a WIP place of the project look again now, and nudges every engine. It runs after the commit (Tx.Wake: the engine's lock order).
func (e *eng) wakeWip(tx Tx, project int64) {
	e.wakeCards(tx, `state='waiting_wip' AND project_id=$1`, project)
}

// givePlacesBack runs once when the engine starts: the version before let a card that waits for a person keep its place. Running it again changes nothing.
func (e *eng) givePlacesBack(ctx context.Context) error {
	_, err := e.pool.Exec(ctx, `WITH given AS (UPDATE ao.cards SET wip_held=false, wip_back=true WHERE wip_held AND state IN (`+parkedStates+`) RETURNING project_id)
		UPDATE ao.cards SET due_at=now() WHERE state='waiting_wip' AND project_id IN (SELECT project_id FROM given)`)
	return err
}
