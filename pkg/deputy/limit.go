// A check that ends on the model's limit without a verdict is not an answer: its open row goes back to the queue and runs once the wait is over, at most LimitRuns times in a row.
package deputy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/hold"
)

// LimitRuns is how many runs in a row may end on the model's limit, for a check and for a scheduled task.
const LimitRuns = 3

// lastRecorded is the highest attempt of the placement of the row d that has a verdict: the attempts above it are the runs in a row that ended on the limit.
const lastRecorded = `coalesce((SELECT max(x.attempt) FROM ao.deputy_checks x WHERE x.card_id=d.card_id AND x.placement=d.placement AND x.verdict IS NOT NULL),0)`

func (c *Checks) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// again puts the open check of an ended run back in the queue, with the card's history naming the run; false when this was the last run it gets. A row that was recorded or claimed
// meanwhile is left as it is.
func (c *Checks) again(ctx context.Context, rowID int64, key string, runID int64) (bool, error) {
	queued := true
	err := pgx.BeginFunc(ctx, c.DB, func(tx pgx.Tx) error {
		var runs int
		var card, project int64
		err := tx.QueryRow(ctx, `SELECT d.attempt-`+lastRecorded+`, d.card_id, k.project_id FROM ao.deputy_checks d JOIN ao.cards k ON k.id=d.card_id
			WHERE d.id=$1 AND d.run_id=$2 AND d.verdict IS NULL AND d.claim IS NULL FOR UPDATE OF d`, rowID, runID).Scan(&runs, &card, &project)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		if runs >= LimitRuns {
			queued = false
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE ao.deputy_checks SET run_id=NULL, attempt=attempt+1 WHERE id=$1`, rowID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, project_id, card_id, run_id, summary) VALUES ((SELECT id FROM ao.actors WHERE name='system'),'card','deputy.wait',$1,$2,$3,$4)`,
			project, card, runID, fmt.Sprintf("Done check of %s: run R-%d ended on the model's limit without a verdict (%d of %d in a row); the same check waits and runs again.", key, runID, runs, LimitRuns))
		return err
	})
	return queued, err
}

// overloadedUntil is when a check whose run of runKey ended on the limit with no hold on the provider (a plain overload) may start again; zero when that run did not, or a hold ran past
// its end (pkg/hold then says the wait). It is read from the run, so a restart keeps it.
func (c *Checks) overloadedUntil(ctx context.Context, h hold.State, runKey string) (time.Time, error) {
	var ended time.Time
	err := c.DB.QueryRow(ctx, `SELECT ended_at FROM ao.runs WHERE run_key=$1 AND status='failed' AND exit_code=12 AND ended_at IS NOT NULL`, runKey).Scan(&ended)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && h.Until.After(ended) {
		return time.Time{}, nil
	} else if err != nil {
		return time.Time{}, err
	}
	return ended.Add(hold.Backoff(ctx, c.DB)), nil
}

// waitsOverload says whether the queued attempt still waits out the overload that ended the one before it.
func (c *Checks) waitsOverload(ctx context.Context, uid string, placement, attempt int) (bool, error) {
	_, h, err := hold.OfAgent(ctx, c.DB, Agent)
	if err != nil {
		return false, err
	}
	until, err := c.overloadedUntil(ctx, h, RunKey(uid, placement, attempt-1))
	return until.After(c.now()), err
}

// LimitWait is what the card's page says of a queued check that waits for the model: "" when it waits for none, or would not start on its own anyway.
func (c *Checks) LimitWait(ctx context.Context, key string) (string, error) {
	var uid string
	var placement, attempt int
	var repeated, system bool
	err := c.DB.QueryRow(ctx, `SELECT k.uid::text, d.placement, d.attempt, d.attempt-1>`+lastRecorded+`, d.started_by=(SELECT id FROM ao.actors WHERE name='system')
		FROM ao.deputy_checks d JOIN ao.cards k ON k.id=d.card_id AND k.placement_seq=d.placement JOIN ao.projects p ON p.id=k.project_id
		WHERE p.prefix||'-'||k.no=$1 AND k.state='done' AND d.verdict IS NULL AND d.run_id IS NULL`, key).Scan(&uid, &placement, &attempt, &repeated, &system)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	if system {
		if auto, err := c.Unattended(ctx); err != nil || !auto {
			return "", err
		}
	}
	_, h, err := hold.OfAgent(ctx, c.DB, Agent)
	if err != nil {
		return "", err
	}
	now := c.now()
	if h.Holds(now) {
		return "Waits for the model's limit. " + h.Words(now) + ".", nil
	}
	if !repeated {
		return "", nil
	}
	until, err := c.overloadedUntil(ctx, h, RunKey(uid, placement, attempt-1))
	if err != nil || !until.After(now) {
		return "", err
	}
	return "Waits for the model: it is overloaded, tried again at " + hold.Clock(until, now) + ".", nil
}
