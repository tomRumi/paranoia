package engine

import (
	"fmt"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
)

// A move or a re-run by any role but the owner is an agent acting on the workflow's "Who may move what" table. The table says which columns; what is here holds whatever it says.
const (
	ownerRole  = "owner"
	deputyRole = "deputy-owner"
)

func delegated(cmd contract.Command) bool { return cmd.Role != ownerRole }

// (The system project holds no cards: the database refuses them.)
// delegatedRefusal is what such a command may never do on this card, read under the card's row lock: go on past a question or a restore that waits for the owner,
// or be done without a reason.
func delegatedRefusal(tx Tx, c *card, cmd contract.Command) string {
	if !delegated(cmd) {
		return ""
	}
	var question string
	if err := tx.QueryRow(tx.ctx, `SELECT title FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND status='waiting' ORDER BY id LIMIT 1`, c.ID).Scan(&question); err == nil {
		return c.key() + " waits for the owner's answer (" + question + "): only the owner moves it on."
	} else if err != pgx.ErrNoRows {
		panic(err)
	}
	// ask_owner writes only an Inbox row (no Decision): a move would take the card from under it and close it unanswered
	if err := tx.QueryRow(tx.ctx, `SELECT title FROM ao.inbox_items WHERE card_id=$1 AND kind='question' AND status='open' ORDER BY id LIMIT 1`, c.ID).Scan(&question); err == nil {
		return c.key() + " waits for the owner's answer (" + question + "): only the owner moves it on."
	} else if err != pgx.ErrNoRows {
		panic(err)
	}
	var restore bool
	tx.Q1(`SELECT restore_key IS NOT NULL FROM ao.cards WHERE id=$1`, []any{c.ID}, &restore)
	if restore {
		return c.key() + " has a restore of its target open: that is the owner's."
	}
	if cmd.Reason == "" {
		return "a reason is required to move or re-run a card."
	}
	return ""
}

// notAllowed is the refusal of a move the table does not give the role: for any role but the owner it names the page that does.
func notAllowed(tx Tx, c *card, g *graph.Graph, cmd contract.Command, from, to string) string {
	move := c.key() + " cannot move from " + name(g, from) + " to " + name(g, to)
	if !delegated(cmd) {
		return move + " (the workflow does not allow it)."
	}
	var slug string
	tx.Q1(`SELECT w.slug FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id WHERE p.id=$1`, []any{c.Project}, &slug)
	return move + " (the workflow does not allow " + cmd.Role + " that move). The owner decides it on Who may move what: /workflows/" + slug +
		"/moves. A card already in a stage follows the workflow version it started with."
}

// passRefusal is why the card may not go on to the stage `to`, or "". Leaving a stage needs that stage's exit gates passed now; a move to Done needs every gate on the way (design 4.4, 4.9:
// refused with words, the card does not land at the gate). A move to Backlog or Blocked leaves gates alone. For the owner a card in the Backlog leaves no stage (it is placed by place()).
// Only the owner skips a gate or ends a card: for anyone else every gate that lies before the target counts, from the Backlog too, and Done is not theirs.
func (e *eng) passRefusal(tx Tx, c *card, g *graph.Graph, cmd contract.Command, gateFrom string, to graph.StageInfo) string {
	if delegated(cmd) && to.Kind == "done" {
		return "only the owner moves " + c.key() + " to " + name(g, to.Key) + "."
	}
	if to.Implicit || c.State == "idle" && !delegated(cmd) {
		return ""
	}
	if gate := e.firstUnpassedGate(tx, c, g, gateFrom, to.Key, delegated(cmd)); gate != nil {
		return fmt.Sprintf("the gate %q before %s has not been passed for %s.", gate.Cfg.Name, name(g, to.Key), c.key())
	}
	return ""
}

// withReason adds the reason of an agent's move to its history line (a move to Blocked says it already).
func withReason(g *graph.Graph, cmd contract.Command, to, summary string) string {
	if !delegated(cmd) || to == g.Implicit["blocked"].Key {
		return summary
	}
	return summary + ": " + cmd.Reason
}
