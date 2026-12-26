package runs

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/contract"
)

// SaveOrder sets the owner's order of a project's cards: keys, first to last. Every card left out leaves the order. An empty list ends the run.
func (r *Runs) SaveOrder(ctx context.Context, project int64, keys []string, by contract.ActorID) error {
	err := pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM ao.projects WHERE id=$1 FOR UPDATE`, project); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE ao.cards SET run_position=NULL WHERE project_id=$1 AND run_position IS NOT NULL`, project); err != nil {
			return err
		}
		for i, key := range keys {
			tag, err := tx.Exec(ctx, `UPDATE ao.cards c SET run_position=$3 FROM ao.projects p WHERE p.id=c.project_id AND c.project_id=$1 AND p.prefix||'-'||c.no=$2
				AND c.state<>'done' AND c.backlog_list<>'closed' AND c.run_position IS NULL`, project, key, i+1)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return contract.Refuse(409, "%s cannot be in the order: it is not a card of this project, it is Done or closed, or it is listed twice", key)
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ao.project_runs(project_id) VALUES ($1) ON CONFLICT DO NOTHING`, project); err != nil {
			return err
		}
		return record(ctx, tx, project, by, "project.order", "order of the cards: "+strings.Join(keys, ", "))
	})
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == deadlock { // a wait was being set, which locks the cards before the project (PAR-216)
		return contract.Refuse(409, "a card of the order was being changed at the same moment, so nothing changed. Try again")
	}
	return err
}

// SaveOrderOf is SaveOrder of a project named by its slug (the deputy-owner's projects_set_order).
func (r *Runs) SaveOrderOf(ctx context.Context, slug string, keys []string, by contract.ActorID) error {
	var id int64
	if err := r.DB.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug=$1 AND archived_at IS NULL`, slug).Scan(&id); errors.Is(err, pgx.ErrNoRows) {
		return contract.Refuse(404, "there is no project %s", slug)
	} else if err != nil {
		return err
	}
	return r.SaveOrder(ctx, id, keys, by)
}

// Pause holds the deputy-owner back in this project: it starts, moves and answers nothing, also in a run already going. The cards in work go on.
func (r *Runs) Pause(ctx context.Context, project int64, by contract.ActorID) error {
	return r.set(ctx, project, by, "project.paused", "paused the deputy-owner",
		`INSERT INTO ao.project_runs(project_id, paused) VALUES ($1, true) ON CONFLICT (project_id) DO UPDATE SET paused=true`)
}

// Resume ends a pause and a stop. What happened before does not stop the run again.
func (r *Runs) Resume(ctx context.Context, project int64, by contract.ActorID) error {
	return r.set(ctx, project, by, "project.resumed", "resumed the deputy-owner",
		`INSERT INTO ao.project_runs(project_id) VALUES ($1) ON CONFLICT (project_id) DO UPDATE SET paused=false, stopped='', stopped_at=NULL, since=now()`)
}

func (r *Runs) set(ctx context.Context, project int64, by contract.ActorID, action, summary, sql string) error {
	return pgx.BeginFunc(ctx, r.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, sql, project); err != nil {
			return err
		}
		return record(ctx, tx, project, by, action, summary)
	})
}

func record(ctx context.Context, tx pgx.Tx, project int64, by contract.ActorID, action, summary string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,summary) VALUES ($1,'config',$2,$3,$4)`, int64(by), action, project, summary); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT pg_notify('ao','')`)
	return err
}
