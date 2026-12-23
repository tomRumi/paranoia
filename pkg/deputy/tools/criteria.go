package tools

import (
	"context"

	"agent_orchestrator/pkg/store"
)

type criterion struct{ ID, Text, Grade string }

// criteriaOf is the card's acceptance criteria as the card page lists them, each with its id and grade.
func (s *Server) criteriaOf(ctx context.Context, card int64) ([]criterion, error) {
	all, err := store.Criteria(ctx, s.DB, card)
	if err != nil {
		return nil, err
	}
	var out []criterion
	for _, c := range all {
		grade := "not tested"
		if c.Passed != nil {
			if grade = "fail"; *c.Passed {
				grade = "pass"
			}
		}
		out = append(out, criterion{c.ID, c.Text, grade})
	}
	return out, nil
}
