package broker

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/store"
)

// gradeCriteria writes the run's grades on the criteria rows. Beside other checks of a Checks step a fail stays: a pass does not replace what another check failed.
func (lr *liveRun) gradeCriteria(ctx context.Context, tx pgx.Tx, a typedResult) error {
	// the rows are held, so two checks that submit at once see each other's result
	if _, err := tx.Exec(ctx, `SELECT 1 FROM ao.card_criteria WHERE card=$1 ORDER BY ordinal FOR UPDATE`, lr.grant.CardID); err != nil {
		return err
	}
	beside, err := store.CheckGrades(ctx, tx, lr.grant.RunID)
	if err != nil {
		return err
	}
	for _, c := range a.Criteria {
		id, passed, by := strings.ToUpper(strings.TrimSpace(c.ID)), c.Grade == "pass", lr.grant.RunID
		for _, o := range beside[store.CriterionID(c.ID)] {
			if passed && !o.Passed {
				passed, by = false, o.Run
			}
		}
		if err := store.GradeCriterion(ctx, tx, lr.grant.CardID, lr.writer(), id, &passed, store.RunRef(by)); err != nil {
			return err
		}
	}
	return nil
}
