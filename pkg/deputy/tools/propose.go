package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"agent_orchestrator/pkg/deputy"
)

func (s *Server) proposeStart(ctx context.Context, by deputy.Caller, args json.RawMessage) (string, error) {
	var in struct{ Card string }
	if err := decode(args, &in); err != nil {
		return "", err
	}
	if !by.Asked || s.Runs == nil {
		return "", fmt.Errorf("refused: a start is proposed only in a turn the owner typed")
	}
	item, err := s.Runs.Propose(ctx, in.Card, by.RunID)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Proposed. The owner has a Start button for %s here and at /inbox/%d. Nothing moves until they press it.", in.Card, item), nil
}
