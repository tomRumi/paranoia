package tools

import (
	"context"

	"agent_orchestrator/pkg/store"
)

// Parts of get_card.

// checkOf is the deputy-owner check of the card's placement, nil when there is none.
func (s *Server) checkOf(ctx context.Context, id int64, placement int) map[string]any {
	var verdict, claim *string
	var summary, evidence string
	var runID *int64
	var attempt int
	var fromChat bool
	if s.DB.QueryRow(ctx, `SELECT verdict, claim, summary, evidence, run_id, attempt, from_chat FROM ao.deputy_check_latest WHERE card_id=$1 AND placement=$2`, id, placement).
		Scan(&verdict, &claim, &summary, &evidence, &runID, &attempt, &fromChat) == nil {
		return map[string]any{"verdict": verdict, "claim": claim, "summary": summary, "evidence": evidence, "run": runID, "attempt": attempt, "from_chat": fromChat}
	}
	return nil
}

// criteriaAndClosed reads a card's criteria and, for a closed card, why it was closed and by whom.
func (s *Server) criteriaAndClosed(ctx context.Context, id int64, key string) ([]criterion, string, error) {
	criteria, err := s.criteriaOf(ctx, id)
	if err != nil {
		return nil, "", err
	}
	closed, err := store.ClosedCards(ctx, s.DB, "", key)
	if err != nil || len(closed) != 1 {
		return criteria, "", err
	}
	x := closed[0]
	words := x.Words() + ", by " + x.By + " on " + x.At.UTC().Format("2006-01-02")
	if x.Note != "" {
		words += ": " + x.Note
	}
	return criteria, words, nil
}
