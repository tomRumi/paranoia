package engine

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/graph"
)

// conditionTick routes a card by the result of the steps that lead to the condition.
func (e *eng) conditionTick(tx Tx, c *card, g *graph.Graph, n *graph.Node) error {
	if pn, live := publishBefore(g, n); pn != nil { // this Live check was started because the publish state was unknown: the owner is asked with what it saw, nothing is routed
		var st string
		if tx.QueryRow(tx.ctx, `SELECT status FROM ao.effects WHERE key=$1`, e.publishKey(tx, c, pn)).Scan(&st) == nil && st == "unknown" {
			return e.unknownAfterLiveCheck(tx, c, g, pn, live)
		}
	}
	// only the steps that lead here speak, and only what they said in this placement
	steps, _ := g.Producers(n.ID)
	keys, names := make([]string, len(steps)), make([]string, len(steps))
	for i, s := range steps {
		keys[i], names[i] = fmt.Sprintf("card:%s:p%d:%s:%%", c.UID, c.Placement, s), fmt.Sprintf("%q", g.Node(s).Cfg.Name)
	}
	var v *string
	err := tx.QueryRow(tx.ctx, `SELECT result->>$2 FROM ao.runs WHERE card_id=$1 AND status='ok' AND result IS NOT NULL AND run_key LIKE ANY($3) ORDER BY id DESC LIMIT 1`, c.ID, n.Cfg.On, keys).Scan(&v)
	if err == pgx.ErrNoRows {
		e.block(tx, c, "AGENT", fmt.Sprintf("No route at %q: no result of %s since the card was last placed. Move the card back before that step so it runs again.", n.Cfg.Name, cmp.Or(strings.Join(names, " or "), "an agent step")))
		return nil
	}
	if err != nil {
		panic(err)
	}
	if v == nil {
		e.block(tx, c, "AGENT", fmt.Sprintf("No route at %q: the last result has no %q.", n.Cfg.Name, n.Cfg.On))
		return nil
	}
	ed, ok := g.EdgeOf(n.ID, *v)
	if !ok {
		e.block(tx, c, "AGENT", fmt.Sprintf("No route at %q: the result %q is not one of %v.", n.Cfg.Name, *v, n.Cfg.Values))
		return nil
	}
	if ed.Counted() {
		c.sendingBack("condition", ed.RoundKey())
	}
	e.hist(tx, 0, "card", "card.routed", c, 0, fmt.Sprintf("%s: %s", n.Cfg.Name, *v))
	c.back = ""
	why := fmt.Sprintf("%s reported %s", n.Cfg.Name, *v)
	e.noteRouted(tx, c, g, n.ID, ed)
	return e.applyEdge(tx, c, g, ed, why)
}
