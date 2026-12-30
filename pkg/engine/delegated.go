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

// untickedNow: a card in work follows the version it started with, but a tick the owner has taken away since counts at once.
func (e *eng) untickedNow(tx Tx, c *card, cmd contract.Command, from, to string) string {
	if !delegated(cmd) {
		return ""
	}
	if _, cur := e.currentVersion(tx, c.Project); !cur.CanMove(cmd.Role, from, to) {
		return notAllowed(tx, c, cur, cmd, from, to)
	}
	return ""
}

// twoStepsBack: a card Blocked in a later stage goes back to an earlier one in two ticked moves (Blocked to where it stopped, then on to `to`), in the one transaction, so no run starts
// in between. It is for an agent; both moves are checked before the first is made.
func (e *eng) twoStepsBack(tx Tx, c *card, g *graph.Graph, cmd contract.Command, via, to string) bool {
	if !delegated(cmd) || c.State != "blocked" || via == "" || to == via {
		return false
	}
	_, cur := e.currentVersion(tx, c.Project)
	for _, x := range []*graph.Graph{g, cur} {
		if !x.CanMove(cmd.Role, g.Implicit["blocked"].Key, via) || !x.CanMove(cmd.Role, via, to) {
			return false
		}
	}
	for _, s := range g.Stages() {
		switch s.Key {
		case to:
			return !s.Implicit
		case via:
			return false
		}
	}
	return false
}

// roleAllows is which commands a role sends at all.
func roleAllows(cmd contract.Command) error {
	if cmd.Role == "" {
		return contract.Refuse(403, "you may not change cards")
	}
	if cmd.Role == deputyRole && cmd.Kind != "move" && cmd.Kind != "rerun" && cmd.Kind != "answer_for_owner" { // it moves, re-runs and answers from a source; the gates and Decisions are the owner's
		return contract.Refuse(403, "the deputy-owner can only move and re-run a card, and answer a question from a source")
	}
	if cmd.Kind == "answer_for_owner" && cmd.Role != deputyRole {
		return contract.Refuse(403, "only the deputy-owner answers from a source")
	}
	switch cmd.Kind {
	case "approve", "send_back", "decide", "answer", "restore", "publish_unreviewed", "start_anyway": // design 12 and 13.4: the owner role alone passes a gate, answers a question put to the owner and restores a target (rule M7: written here once)
		if !cmd.Decider {
			return contract.Refuse(403, "only the owner can approve, send back, decide, answer, restore, publish without another round or start a waiting card anyway")
		}
	}
	return nil
}

// mayMove is why this move from column `from` to `to` is refused by who moves, or "": the card's own version's table, a tick taken away since, and what holds for a start the
// deputy-owner makes by itself.
func (e *eng) mayMove(tx Tx, c *card, g *graph.Graph, cmd contract.Command, from, to string) string {
	if !g.CanMove(cmd.Role, from, to) {
		return notAllowed(tx, c, g, cmd, from, to)
	}
	if c.State != "idle" && c.WFV != 0 {
		return e.untickedNow(tx, c, cmd, from, to)
	}
	if byItself(cmd) && c.State == "idle" && to != g.Implicit["backlog"].Key && to != g.Implicit["blocked"].Key {
		return e.startRefusal(tx, c)
	}
	return ""
}
