package render

// The duty to hand in the owner's decision is written for exactly the steps the broker asks it at (graph.OwnerGateAfter), and what was answered on the card reaches the next agent uncut, with the account that entered it.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/decision"
	"agent_orchestrator/pkg/store"
)

// DecisionHeading starts the duty's line, at a line start. The fake harness hands in a decision when it finds it.
const DecisionHeading = "Decision for the owner:"

func (r *Renderer) decisionText(ctx context.Context, x *run) (string, error) {
	g, err := r.graphOf(ctx, x)
	if err != nil || g == nil {
		return "", err
	}
	words, err := store.RunVerdicts(ctx, r.Pool, x.ID)
	if err != nil {
		return "", err
	}
	// the words to try: the ones the step accepts; where it lists none, any word at all
	try, free := words, false
	if len(try) == 0 {
		try, free = []string{"done"}, true
	}
	var owing []string
	gate := ""
	for _, w := range try {
		if id, ok := g.OwnerGateAfter(x.Node, w); ok {
			owing = append(owing, w)
			gate = g.Node(id).Cfg.Name
		}
	}
	var b strings.Builder
	if len(owing) > 0 {
		when := "with the verdict " + strings.Join(owing, " or ")
		if free {
			when = "with any verdict but could_not_finish"
		}
		fmt.Fprintf(&b, "%s your result goes to the owner's gate %q, so submit_result %s needs decision, or it is refused: %s.\n\n", DecisionHeading, gate, when, decision.Format(true))
	}
	var role string
	err = r.Pool.QueryRow(ctx, `SELECT a.move_role FROM ao.runs r JOIN ao.agents a ON a.id=r.agent_id WHERE r.id=$1`, x.ID).Scan(&role)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if role == "tester" {
		var chosen, account, kind string
		err := r.Pool.QueryRow(ctx, `SELECT d.chosen, a.name, a.kind FROM ao.decisions d JOIN ao.actors a ON a.id=d.decided_by WHERE d.card_id=$1 AND `+enteredGate+` ORDER BY d.id DESC LIMIT 1`, x.CardID).Scan(&chosen, &account, &kind)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		if chosen == "send_back" {
			word := "bug"
			if g.ReadByGate(x.Node) {
				word = "send_back"
			}
			fmt.Fprintf(&b, "%s sent the work back (the words are under what was answered on the card). If they ask for a change, answer with the verdict %s and say what to change: it is the only way from here to the step that changes it.\n\n", named(account, kind), word)
		}
	}
	return b.String(), nil
}

// ownerNameText gives every step the owner's login name: ask_owner and file_decision, which any step may call, tell the agent to write it.
func (r *Renderer) ownerNameText(ctx context.Context) string {
	name := store.OwnerName(ctx, r.Pool)
	if name == "the owner" { // a box with no owner yet has no name to give
		return ""
	}
	return fmt.Sprintf("The owner's login name is %q: a text for the owner names them by it.\n\n", name)
}

// enteredGate picks the gate decisions (d, decided by a) that somebody entered: a person's, or any account's send-back that is not a run's verdict (the engine's "no gate required" and verdicts are neither).
const enteredGate = `d.kind='gate' AND (a.kind='user' OR d.chosen='send_back' AND d.run_id IS NULL)`

// named is an account's name as a text shows it, saying so when it is not a person's.
func named(account, kind string) string {
	switch {
	case account == "":
		return "someone"
	case kind == "agent":
		return account + " (an agent)"
	case kind == "system":
		return account + " (the engine)"
	}
	return account
}

type said struct {
	at   time.Time
	text string
}

// answers is what was answered on the card since `since`: gates, agents' questions and decisions, and the engine's questions, each with the account that entered it. The whole words, quoted as data.
// A question's account is that of its card.answered history row, written in the transaction that resolved the item; a decision's is its decided_by.
func (r *Renderer) answers(ctx context.Context, card int64, since time.Time) ([]said, error) {
	rows, err := r.Pool.Query(ctx, `SELECT d.decided_at, a.name, a.kind, format('answered the gate %s with %s', to_json(d.title), replace(d.chosen,'_',' ')), d.why
			FROM ao.decisions d JOIN ao.actors a ON a.id=d.decided_by WHERE d.card_id=$1 AND `+enteredGate+` AND d.decided_at>$2
		UNION ALL SELECT i.resolved_at, coalesce(a.name,''), coalesce(a.kind,''), format('answered a %s %s', i.kind, to_json(CASE WHEN i.kind='question' THEN coalesce(nullif(i.body,''), i.title) ELSE coalesce((SELECT d.title FROM ao.decisions d WHERE d.id=i.decision_id AND d.kind='choice'), i.title) END)), i.answer
			FROM ao.inbox_items i LEFT JOIN ao.actors a ON a.id=coalesce((SELECT d.decided_by FROM ao.decisions d WHERE d.id=i.decision_id),
				(SELECT h.actor_id FROM ao.history h WHERE h.card_id=i.card_id AND h.action='card.answered' AND h.at=i.resolved_at LIMIT 1))
			WHERE i.card_id=$1 AND i.kind IN ('question','decision') AND i.status='resolved' AND i.answer IS NOT NULL AND i.answer<>'rerun' AND i.resolved_at>$2
		ORDER BY 1`, card, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []said
	for rows.Next() {
		var s said
		var account, kind, words string
		if err := rows.Scan(&s.at, &account, &kind, &s.text, &words); err != nil {
			return nil, err
		}
		s.text = named(account, kind) + " " + s.text + ":\n" + strings.TrimSuffix(quoted(words), "\n")
		out = append(out, s)
	}
	return out, rows.Err()
}

// answerer names the account whose answer to a question of this card is the given text; "Someone" when the record has none.
func (r *Renderer) answerer(ctx context.Context, card int64, answer string) string {
	var account, kind string
	err := r.Pool.QueryRow(ctx, `SELECT a.name, a.kind FROM ao.inbox_items i JOIN ao.history h ON h.card_id=i.card_id AND h.action='card.answered' AND h.at=i.resolved_at JOIN ao.actors a ON a.id=h.actor_id
		WHERE i.card_id=$1 AND i.kind='question' AND i.status='resolved' AND i.answer=$2 ORDER BY i.id DESC LIMIT 1`, card, answer).Scan(&account, &kind)
	if err != nil {
		return "Someone"
	}
	return named(account, kind)
}

// spokenText puts words after a colon: one line as it is, more than one quoted, so none reads as a heading.
func spokenText(s string) string {
	if q := quoted(s); q != "> "+s+"\n" {
		return "\n" + strings.TrimSuffix(q, "\n")
	}
	return " " + s
}

// answersSection is history.md's part for them, "" when there are none.
func (r *Renderer) answersSection(ctx context.Context, card int64) (string, error) {
	all, err := r.answers(ctx, card, time.Time{})
	if err != nil || len(all) == 0 {
		return "", err
	}
	var b strings.Builder
	b.WriteString("## What was answered on the card (each account's words, in full)\n\n")
	for _, s := range all {
		fmt.Fprintf(&b, "- %s %s\n", s.at.UTC().Format("2006-01-02 15:04"), s.text)
	}
	b.WriteString("\n")
	return b.String(), nil
}

// verdictText is the vocabulary of this step, read from the graph (store.RunVerdicts). submit_result refuses any other (pkg/broker/result.go), so the run is told the words here; where an agent's
// gate reads the verdict (gateStep) it is told what each does. Nothing for a step that lists none: the role's own words apply.
func verdictText(words []string, gateStep bool) string {
	if len(words) == 0 {
		return ""
	}
	why := "The workflow routes on these and a result with any other word is refused"
	if gateStep {
		why = "approve: the card goes on. send_back: it goes back to the step that did the work, with your words. escalate: the owner is asked, and your result carries the decision. Any other word is refused"
	}
	return fmt.Sprintf("Verdict words for submit_result at this step: %s. %s; if you cannot finish, submit could_not_finish.\n\n", strings.Join(words, ", "), why)
}
