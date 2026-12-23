package store

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
)

// The criteria writes of a triage (the deputy-owner's): the card page's own writes, only for a card that waits in a Backlog, checked in the transaction that writes (inBacklog). No grade.

const (
	MaxCriteria       = 40   // in one call
	MaxCriterionChars = 2000 // one criterion's text
)

// CheckCriteria refuses a list of new criteria as a whole: one that cannot be written means none is.
func CheckCriteria(texts []string) error {
	if len(texts) > MaxCriteria {
		return ErrInput(fmt.Sprintf("At most %d criteria in one call.", MaxCriteria))
	}
	for i, t := range texts {
		if err := checkCriterion(t); err != nil {
			return ErrInput(fmt.Sprintf("Criterion %d: %s", i+1, err))
		}
	}
	return nil
}

func checkCriterion(text string) error {
	switch {
	case strings.TrimSpace(text) == "":
		return ErrInput("A criterion needs its text: one property that pass or fail can decide.")
	case utf8.RuneCountInString(text) > MaxCriterionChars:
		return ErrInput(fmt.Sprintf("A criterion is at most %d characters.", MaxCriterionChars))
	}
	return nil
}

func (s *Cards) backlogCriteria(ctx context.Context, key string, by contract.ActorID, do func(tx pgx.Tx, card int64, w Writer) error) error {
	return s.criteriaTx(ctx, key, by, func(tx pgx.Tx, card int64, w Writer) error {
		if err := inBacklog(ctx, tx, card, key); err != nil {
			return err
		}
		return do(tx, card, w)
	})
}

// AddBacklogCriteria adds the criteria in their order, all or none, and returns their ids.
func (s *Cards) AddBacklogCriteria(ctx context.Context, key string, texts []string, by contract.ActorID) (ids []string, err error) {
	if len(texts) == 0 {
		return nil, ErrInput("Give at least one criterion.")
	}
	if err := CheckCriteria(texts); err != nil {
		return nil, err
	}
	err = s.backlogCriteria(ctx, key, by, func(tx pgx.Tx, card int64, w Writer) error {
		for _, t := range texts {
			id, err := AddCriterion(ctx, tx, card, w, t)
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

func (s *Cards) EditBacklogCriterion(ctx context.Context, key, id, text string, by contract.ActorID) error {
	if err := checkCriterion(text); err != nil {
		return err
	}
	return s.backlogCriteria(ctx, key, by, func(tx pgx.Tx, card int64, w Writer) error { return EditCriterion(ctx, tx, card, w, id, text) })
}

func (s *Cards) DeleteBacklogCriterion(ctx context.Context, key, id string, by contract.ActorID) error {
	return s.backlogCriteria(ctx, key, by, func(tx pgx.Tx, card int64, w Writer) error { return DeleteCriterion(ctx, tx, card, w, id) })
}
