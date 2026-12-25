package work

import (
	"context"
	"net/http"

	"agent_orchestrator/pkg/contract"
)

// The card's research (PAR-170): what its agents asked the researcher, on the card page, and Paranoia's own warning in a gate's pane when screening did not clear an answer.

type researchVM struct {
	Question, Answer, Agent, State, Why, Warning string
	Run, ResearchRun                             int64
	Late                                         bool // answered after the asker had handed in its result
}

func (w *W) cardResearch(ctx context.Context, cardID int64) ([]researchVM, error) {
	rows, err := w.DB.Query(ctx, `SELECT q.question, coalesce(q.answer,''), a.name, q.state, coalesce(q.why,''), coalesce(q.screen_outcome,''), q.screen_score, coalesce(q.screen_reason,''), q.run_id, coalesce(q.research_run_id,0),
			coalesce(p.status='ok' AND q.closed_at>p.ended_at, false)
		FROM ao.card_research q JOIN ao.runs p ON p.id=q.run_id JOIN ao.agents a ON a.id=p.agent_id WHERE q.card_id=$1 ORDER BY q.id`, cardID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []researchVM
	for rows.Next() {
		var v researchVM
		var outcome, reason string
		var score *float64
		if err := rows.Scan(&v.Question, &v.Answer, &v.Agent, &v.State, &v.Why, &outcome, &score, &reason, &v.Run, &v.ResearchRun, &v.Late); err != nil {
			return nil, err
		}
		if v.State == contract.ResearchAnswered {
			v.Warning = contract.ResearchWarning(outcome, score, reason)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// gateWarnings are the warnings of the answers asked for in the card's present placement, by the card (key) or by the Inbox item (when key is "").
func (w *W) gateWarnings(r *http.Request, key string, item int64) ([]string, error) {
	rows, err := w.DB.Query(r.Context(), `SELECT q.screen_outcome, q.screen_score, coalesce(q.screen_reason,'') FROM ao.card_research q JOIN ao.cards c ON c.id=q.card_id JOIN ao.projects p ON p.id=c.project_id JOIN ao.runs a ON a.id=q.run_id
		WHERE q.state='answered' AND a.run_key ~ (':p'||c.placement_seq||':') AND (p.prefix||'-'||c.no=$1 OR c.id=(SELECT card_id FROM ao.inbox_items WHERE id=$2)) ORDER BY q.id`, key, item)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var outcome, reason string
		var score *float64
		if err := rows.Scan(&outcome, &score, &reason); err != nil {
			return nil, err
		}
		if warn := contract.ResearchWarning(outcome, score, reason); warn != "" {
			out = append(out, warn)
		}
	}
	return out, rows.Err()
}
