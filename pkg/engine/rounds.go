package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/graph"
)

// Entries of cards.rounds beside the step ids: the conflicts with the base branch since it was last brought in cleanly, and the rounds no count holds any more.
// Every entry is part of totalRounds, so a count can start again without an outside key coming back.
const (
	conflictRounds = "@conflict"
	pastRounds     = "@past"
)

// sendingBack marks the history rows of a send-back that count k is about to take.
func (c *card) sendingBack(kind, k string) {
	c.back, c.count = c.backKind(kind, k), k
}

func (e *eng) saveRounds(tx Tx, c *card) {
	b, _ := json.Marshal(c.Rounds)
	tx.X(`UPDATE ao.cards SET rounds=$2 WHERE id=$1`, c.ID, b)
}

// restart starts a count again.
func (e *eng) restart(tx Tx, c *card, k string) {
	if c.Rounds[k] == 0 {
		return
	}
	c.Rounds[pastRounds] += c.Rounds[k]
	delete(c.Rounds, k)
	e.saveRounds(tx, c)
}

// outOfRounds blocks the card and asks "continue or stop" about the count k that ran out at step from. The card holds one sentence; the question lists the rounds too.
func (e *eng) outOfRounds(tx Tx, c *card, g *graph.Graph, from, k, why string) error {
	step := from
	if n := g.Node(from); n != nil && n.Cfg.Name != "" {
		step = n.Cfg.Name
	}
	msg := fmt.Sprintf("The spec needs a person: %d rounds at %s, the project allows %d (Review rounds, on the project's Settings). %s", c.Rounds[k], step, c.RoundsMax, why)
	verb, title, item := "rounds", "Rounds exceeded on "+c.key(), c.key()+": the spec needs a person"
	if k == conflictRounds {
		msg = fmt.Sprintf("A conflict with the base branch was not solved: %d send-backs in a row, the project allows %d (Review rounds, on the project's Settings). %s", c.Rounds[k], c.RoundsMax, why)
		verb, title, item = "conflict", "Conflict not solved on "+c.key(), c.key()+": a conflict with the base branch was not solved"
	}
	// A waiting engine Decision comes with a question in the Inbox that has its options as buttons (design 4.9), and no failure notice beside it: one question, one item.
	e.blockCard(tx, c, "OWNER", msg, false)
	// each one is a question of its own: after "continue" the count starts again and can run out again (askOwner numbers them)
	return e.askOwner(tx, c, from, verb, title, item, "Continue or stop", msg+"\n\n"+e.roundList(tx, c, k), []string{"continue", "stop"})
}

// roundList is every round the count k holds, oldest first: the newest send-back rows of that count. A row from an older version names no count and is matched by its step.
func (e *eng) roundList(tx Tx, c *card, k string) string {
	rows, err := tx.Query(tx.ctx, `SELECT summary, at FROM ao.history WHERE card_id=$1
		AND action IN ('gate.sent_back','gate.evidence_missing','card.routed','connector.sent_back','publish.unseen')
		AND (after->>'count'=$2 OR (after->>'count' IS NULL AND after->>'node'=$2 AND (action<>'card.routed' OR after->>'back' IS NOT NULL)))
		ORDER BY id DESC LIMIT $3`, c.ID, k, c.Rounds[k])
	if err != nil {
		panic(err)
	}
	defer rows.Close()
	var said []string
	for rows.Next() {
		var summary string
		var at time.Time
		if err := rows.Scan(&summary, &at); err != nil {
			panic(err)
		}
		if summary = strings.Join(strings.Fields(summary), " "); len(summary) > 300 {
			summary = cut.At(summary, 300) + "..."
		}
		said = append(said, at.UTC().Format("2006-01-02 15:04 UTC")+": "+summary)
	}
	if err := rows.Err(); err != nil {
		panic(err)
	}
	slices.Reverse(said)
	var out []string
	missing := c.Rounds[k] - len(said)
	switch {
	case missing == 1:
		out = append(out, "1 earlier round could not be listed.")
	case missing > 1:
		out = append(out, fmt.Sprintf("%d earlier rounds could not be listed.", missing))
	}
	for i, s := range said {
		out = append(out, fmt.Sprintf("- Round %d, %s", missing+i+1, s))
	}
	return strings.Join(out, "\n")
}
