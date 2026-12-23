package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/evidence"
)

// changeOf is the card's change as it was published (evidence.PublishedChange, the one reading the deputy's pass rests on), cut at evidence.ChangeCut bytes. With no change that landed it is
// empty and the second result says why; the evidence list beside it may hold newer, emptier records (a merge leaves "no change against main").
func (s *Server) changeOf(ctx context.Context, card int64) (body, note string, err error) {
	ch, err := evidence.PublishedChange(ctx, s.DB, card)
	switch {
	case err != nil:
		return "", "", err
	case !ch.Published:
		return "", "no change that landed: " + ch.Why, nil
	case ch.Capped:
		return ch.Body, fmt.Sprintf("the change is cut: read it with get_change, parts 1 to %d. The product's record holds only the first 200000 bytes of it, so a pass cannot rest on it", len(ch.Parts)), nil
	case ch.Cut:
		return ch.Body, fmt.Sprintf("the change is cut: read all of it with get_change, parts 1 to %d; a pass needs every part", len(ch.Parts)), nil
	}
	return ch.Body, "", nil
}

// getChange is one part of the published change, as plain text under a first line "part N of M".
func (s *Server) getChange(ctx context.Context, _ deputy.Caller, args json.RawMessage) (string, error) {
	var in struct {
		Card string
		Part float64 // a JSON number: 2.0 is 2, as the pass rule counts it
	}
	if err := decode(args, &in); err != nil {
		return "", err
	}
	var id int64
	err := s.DB.QueryRow(ctx, `SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1`, in.Card).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("there is no card %s", in.Card)
	} else if err != nil {
		return "", err
	}
	ch, err := evidence.PublishedChange(ctx, s.DB, id)
	switch {
	case err != nil:
		return "", err
	case !ch.Published:
		return "", fmt.Errorf("no change that landed: %s", ch.Why)
	case in.Part != math.Trunc(in.Part) || in.Part < 1 || in.Part > float64(len(ch.Parts)):
		return "", fmt.Errorf("the change of %s has the parts 1 to %d, not %v", in.Card, len(ch.Parts), in.Part)
	}
	return fmt.Sprintf("part %d of %d\n%s", int(in.Part), len(ch.Parts), ch.Parts[int(in.Part)-1]), nil
}
