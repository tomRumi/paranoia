package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	dom "agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/pkg/review"
	"agent_orchestrator/pkg/store"
)

// addReview seeds the weekly review once ever, on every install, and returns what goes under its prompt when it fires.
func addReview(ctx context.Context, sq store.ScheduleQueue, db *pgxpool.Pool) func(context.Context, dom.Claimed) (string, error) {
	if err := sq.AddDuty(ctx, dom.DutyReview, review.Name, review.Prompt, review.Spec, time.Now().UTC()); err != nil {
		fmt.Fprintln(os.Stderr, "serve: schedules: the weekly review task:", err)
	}
	return func(ctx context.Context, c dom.Claimed) (string, error) {
		return review.Message(ctx, db, c, time.Now())
	}
}
