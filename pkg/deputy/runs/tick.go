package runs

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/store"
)

// Watch ticks at every change of a card and every `every`, until ctx ends.
func (r *Runs) Watch(ctx context.Context, every time.Duration) {
	wake := make(chan struct{}, 1)
	go store.Listen(ctx, r.DB, "ao", func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	for {
		if err := r.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("deputy runs: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-time.After(every):
		}
	}
}

// Tick is one pass over every project that has an order, a stop or an open alert of this package.
func (r *Runs) Tick(ctx context.Context) error {
	rows, err := r.DB.Query(ctx, `SELECT id FROM ao.projects WHERE archived_at IS NULL AND id IN (
		SELECT project_id FROM ao.cards WHERE run_position IS NOT NULL UNION SELECT project_id FROM ao.project_runs
		UNION SELECT project_id FROM ao.alerts WHERE cause=$1 AND resolved_at IS NULL) ORDER BY id`, Cause)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := r.project(ctx, id); err != nil {
			errs = append(errs, fmt.Errorf("project %d: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// project: stop if a stop has come up, tell the owner what stands, then start cards while places are free, or propose the next one.
func (r *Runs) project(ctx context.Context, id int64) error {
	for started := 0; ; started++ {
		s, err := r.Read(ctx, id)
		if err != nil {
			return err
		}
		if s.Running() && !s.Paused && s.Stopped == "" {
			why, err := r.stopReason(ctx, s)
			if err != nil {
				return err
			}
			if why != "" {
				if err := r.stop(ctx, id, why); err != nil {
					return err
				}
				if s, err = r.Read(ctx, id); err != nil {
					return err
				}
			}
		}
		if started == 0 && s.Running() && !s.Paused && s.Stopped == "" {
			woke, err := r.wake(ctx, s)
			if err != nil {
				return err
			}
			if woke {
				if s, err = r.Read(ctx, id); err != nil {
					return err
				}
			}
		}
		if err := r.alerts(ctx, s); err != nil {
			return err
		}
		if started == 0 {
			if err := r.propose(ctx, s); err != nil {
				return err
			}
		}
		if !s.Running() || s.Paused || s.Stopped != "" || s.Free <= 0 || started >= len(s.Order) {
			return nil
		}
		next, ok := s.Next()
		if !ok {
			return nil
		}
		if ok, err := r.start(ctx, s, next); err != nil || !ok {
			return err
		}
	}
}

// stopReason is why a running project stops now, or "". The owner's Resume moves `since` on, so what happened before it does not stop it again.
func (r *Runs) stopReason(ctx context.Context, s State) (string, error) {
	if _, err := r.DB.Exec(ctx, `INSERT INTO ao.project_runs(project_id) VALUES ($1) ON CONFLICT DO NOTHING`, s.Project); err != nil {
		return "", err
	}
	var key, what string
	err := r.DB.QueryRow(ctx, `SELECT p.prefix||'-'||c.no, coalesce(h.after->>'tag','') FROM ao.history h JOIN ao.cards c ON c.id=h.card_id JOIN ao.projects p ON p.id=c.project_id
		JOIN ao.project_runs x ON x.project_id=c.project_id
		WHERE c.project_id=$1 AND c.state='blocked' AND h.action='card.blocked' AND h.at>x.since AND h.after->>'cmd' IS NULL AND h.summary NOT LIKE $2
		GROUP BY p.prefix, c.no, h.after->>'node', h.after->>'tag' HAVING count(*)>1 ORDER BY c.no LIMIT 1`, s.Project, store.MissingProgramBlock+"%").Scan(&key, &what) // a missing program is no dead end: the image is repaired, at most DeputyImageTriesMax times
	if err == nil {
		return fmt.Sprintf("%s is blocked a second time at the same step (%s)", key, what), nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	err = r.DB.QueryRow(ctx, `SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id JOIN ao.project_runs x ON x.project_id=c.project_id
		WHERE c.project_id=$1 AND c.run_position IS NOT NULL AND c.state='idle' AND EXISTS (SELECT 1 FROM ao.history h WHERE h.card_id=c.id AND h.action='card.moved' AND h.at>x.since
			AND h.after->>'stage'='backlog' AND h.after->>'role'<>$2) ORDER BY c.run_position LIMIT 1`, s.Project, actorName).Scan(&key)
	if err == nil {
		return key + " was taken out of work by hand", nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	done := 0
	for _, c := range s.Order {
		if c.State == "done" {
			done++
		}
	}
	if done == len(s.Order) {
		return "the last card of the order is Done", nil
	}
	if next, ok := s.Next(); ok && s.Free > 0 && next.Criteria == 0 {
		return next.Key + " has no acceptance criteria", nil
	}
	return "", nil
}

func (r *Runs) stop(ctx context.Context, project int64, why string) error {
	_, err := r.DB.Exec(ctx, `UPDATE ao.project_runs SET stopped=$2, stopped_at=now() WHERE project_id=$1 AND stopped=''`, project, why)
	return err
}

// alerts holds the phone to what stands: one key per stop that needs Resume, one per thing that waits for the owner and one per wait that cannot end. A key that no longer stands is resolved.
func (r *Runs) alerts(ctx context.Context, s State) error {
	want := map[string]string{}
	if s.Running() {
		if s.Stopped != "" {
			want[alertKey(s.Project, fmt.Sprintf("stop.%d", s.stop))] = fmt.Sprintf("The deputy-owner stopped in %s: %s. Press Resume on the project page.", s.Slug, s.Stopped)
		}
		for _, a := range s.Asks {
			if a.Yours {
				want[alertKey(s.Project, a.Ref)] = fmt.Sprintf("The deputy-owner left %s to you in %s: it is still blocked after your answer. Move or re-run it on the card page.", a.Card, s.Slug)
				continue
			}
			want[alertKey(s.Project, a.Ref)] = fmt.Sprintf("The deputy-owner needs your answer in %s: %s. Answer it in the Inbox.", s.Slug, a.Says())
		}
	}
	if s.Live {
		if err := r.endless(ctx, s, want); err != nil {
			return err
		}
	}
	rows, err := r.DB.Query(ctx, `SELECT key FROM ao.alerts WHERE resolved_at IS NULL AND cause=$1 AND starts_with(key, $2)`, Cause, alertKey(s.Project, ""))
	if err != nil {
		return err
	}
	open, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, k := range open {
		if _, ok := want[k]; ok {
			delete(want, k)
		} else if err := r.Alerts.Resolve(ctx, k); err != nil {
			return err
		}
	}
	for k, text := range want {
		if err := r.Alerts.Raise(ctx, s.Project, k, text, Cause); err != nil {
			return err
		}
	}
	return nil
}

// start moves the next card out of the Backlog as the deputy-owner. Two runners may both send it: the engine takes a card out of the Backlog once, and counts the places under the
// project's lock. A refusal that still stands afterwards (the project cannot run the workflow) is a stop, not a try every tick.
func (r *Runs) start(ctx context.Context, s State, c Card) (bool, error) {
	var by int64
	if err := r.DB.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name=$1`, actorName).Scan(&by); err != nil {
		return false, err
	}
	_, err := engine.Apply(ctx, r.Engine, r.DB, contract.Command{ID: fmt.Sprintf("deputy-next:%d:%d:%d", c.ID, c.Placement, time.Now().UnixNano()), Kind: "move", Card: c.ID, Placement: c.Placement,
		ToStage: s.Stage, Round: -1, By: contract.ActorID(by), Role: actorName, Reason: "the next card of the owner's order"})
	var ref contract.Refusal
	if !errors.As(err, &ref) {
		return err == nil, err
	}
	now, rerr := r.Read(ctx, s.Project)
	if rerr != nil {
		return false, rerr
	}
	next, ok := now.Next()
	if !ok || next.ID != c.ID || now.Free <= 0 || now.Paused || !now.Running() {
		return false, nil
	}
	why := c.Key + " could not be started: " + strings.TrimSuffix(ref.Error(), ".")
	if err := r.stop(ctx, s.Project, why); err != nil {
		return false, err
	}
	if now, err = r.Read(ctx, s.Project); err != nil {
		return false, err
	}
	return false, r.alerts(ctx, now)
}
