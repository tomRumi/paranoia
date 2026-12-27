package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/pkg/hold"
)

// deputyOwner is the agent a schedule fires as (pkg/deputy.Agent; a package that reaches pgx cannot be imported here, the same note as actions.DeputyAgent).
const deputyOwner = "deputy-owner"

// deputyLimitRuns is pkg/deputy.LimitRuns, for the same reason.
const deputyLimitRuns = 3

// SchedulesUnit is the Postgres schedules.UnitOfWork.
type SchedulesUnit struct{ DB *pgxpool.Pool }

// Do runs fn in one transaction and commits it only when fn returns nil. A Do inside fn is refused (integrations.BeginUnit).
func (u SchedulesUnit) Do(ctx context.Context, fn func(context.Context, schedules.Repos) error) error {
	ctx, err := integrations.BeginUnit(ctx)
	if err != nil {
		return err
	}
	tx, err := u.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := fn(ctx, scheduleRepos{repos{q: tx}}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Read is the repositories on the pool; their writes fail with integrations.ErrReadOnly.
func (u SchedulesUnit) Read() schedules.Repos { return scheduleRepos{repos{q: u.DB, readOnly: true}} }

type scheduleRepos struct{ repos }

func (r scheduleRepos) History() integrations.HistoryRepo { return historyRepo(r.repos) }
func (r scheduleRepos) Schedules() schedules.Repo         { return scheduleRepo(r.repos) }

type scheduleRepo repos

const scheduleCols = `s.id, s.name, s.prompt, s.spec, s.enabled, s.next_run_at, s.last_run_at, coalesce(s.last_status,''), s.last_note, coalesce(s.last_run_id,0),
	coalesce((SELECT c.id FROM ao.chats c WHERE c.schedule_id=s.id ORDER BY c.id DESC LIMIT 1),0), s.fail_streak, s.created_by, s.created_at, s.duty, s.limit_runs`

func scanSchedule(row pgx.Row) (s schedules.Schedule, err error) {
	err = row.Scan(&s.ID, &s.Name, &s.Prompt, &s.Spec, &s.Enabled, &s.NextRunAt, &s.LastRunAt, &s.LastStatus, &s.LastNote, &s.LastRunID, &s.ChatID, &s.FailStreak, &s.CreatedBy, &s.CreatedAt, &s.Duty, &s.LimitRuns)
	return
}

func (r scheduleRepo) List(ctx context.Context) ([]schedules.Schedule, error) {
	rows, err := r.q.Query(ctx, `SELECT `+scheduleCols+` FROM ao.schedules s WHERE s.removed_at IS NULL ORDER BY lower(s.name), s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []schedules.Schedule
	for rows.Next() {
		s, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	_, h, err := hold.OfAgent(ctx, r.q, deputyOwner)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for i := range out {
		out[i].Waiting = waiting(out[i], h, now)
	}
	return out, nil
}

func (r scheduleRepo) Lock(ctx context.Context, id int64) (schedules.Schedule, error) {
	w, err := repos(r).writer()
	if err != nil {
		return schedules.Schedule{}, err
	}
	s, err := scanSchedule(w.QueryRow(ctx, `SELECT `+scheduleCols+` FROM ao.schedules s WHERE s.id=$1 AND s.removed_at IS NULL FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return schedules.Schedule{}, schedules.ErrNoSchedule
	}
	return s, err
}

// waiting is why a task waits for the model and until when: one that is switched on and not running, and either cut off by the limit or due while the provider is held.
func waiting(s schedules.Schedule, h hold.State, now time.Time) string {
	cut := s.LimitRuns > 0 && s.LastStatus == schedules.Interrupted
	switch {
	case !s.Enabled || s.LastStatus == "running":
		return ""
	case h.Holds(now) && (cut || !s.NextRunAt.After(now)):
		return "Waits for the model's limit. " + h.Words(now) + "."
	case cut && s.NextRunAt.After(now):
		return "Waits for the model: tried again at " + hold.Clock(s.NextRunAt, now) + "."
	case cut:
		return "Waits for the model: it runs again in a moment."
	}
	return ""
}

// scheduleNameTaken maps the unique rule on live names to its refusal.
func scheduleNameTaken(err error, name string) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" && pe.ConstraintName == "schedules_name_live" {
		return schedules.ErrNameTaken(name)
	}
	return err
}

func (r scheduleRepo) Add(ctx context.Context, s schedules.Schedule) (int64, error) {
	w, err := repos(r).writer()
	if err != nil {
		return 0, err
	}
	var id int64
	err = w.QueryRow(ctx, `INSERT INTO ao.schedules(name, prompt, spec, enabled, next_run_at, created_by) VALUES ($1,$2,$3,$4,$5,$6) RETURNING id`,
		s.Name, s.Prompt, s.Spec, s.Enabled, s.NextRunAt, s.CreatedBy).Scan(&id)
	return id, scheduleNameTaken(err, s.Name)
}

func (r scheduleRepo) Save(ctx context.Context, s schedules.Schedule) error {
	w, err := repos(r).writer()
	if err != nil {
		return err
	}
	tag, err := w.Exec(ctx, `UPDATE ao.schedules SET name=$2, prompt=$3, spec=$4, enabled=$5, next_run_at=$6,
		limit_runs = CASE WHEN spec<>$4 OR ($5 AND NOT enabled) THEN 0 ELSE limit_runs END WHERE id=$1 AND removed_at IS NULL`, s.ID, s.Name, s.Prompt, s.Spec, s.Enabled, s.NextRunAt)
	if err = scheduleNameTaken(err, s.Name); err == nil && tag.RowsAffected() == 0 {
		return schedules.ErrNoSchedule
	}
	return err
}

func (r scheduleRepo) Remove(ctx context.Context, id int64) error {
	w, err := repos(r).writer()
	if err != nil {
		return err
	}
	tag, err := w.Exec(ctx, `UPDATE ao.schedules SET removed_at=now(), enabled=false WHERE id=$1 AND removed_at IS NULL`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return schedules.ErrNoSchedule
	}
	return err
}

// ScheduleQueue is the Postgres schedules.Queue.
type ScheduleQueue struct{ DB *pgxpool.Pool }

var _ schedules.Queue = ScheduleQueue{}

func (q ScheduleQueue) Claim(ctx context.Context, now time.Time, max int) ([]schedules.Claimed, error) {
	var out []schedules.Claimed
	err := pgx.BeginFunc(ctx, q.DB, func(tx pgx.Tx) error {
		out = nil
		rows, err := tx.Query(ctx, `SELECT id, name, prompt, spec, created_by, next_run_at, duty, limit_runs, coalesce(last_run_at, next_run_at) FROM ao.schedules
			WHERE enabled AND removed_at IS NULL AND next_run_at <= $1 AND last_status IS DISTINCT FROM 'running'
			ORDER BY next_run_at, id LIMIT $2 FOR UPDATE SKIP LOCKED`, now, max)
		if err != nil {
			return err
		}
		specs := map[int64]string{}
		for rows.Next() {
			var c schedules.Claimed
			var spec string
			if err := rows.Scan(&c.ID, &c.Name, &c.Prompt, &spec, &c.By, &c.Due, &c.Duty, &c.LimitRuns, &c.CutAt); err != nil {
				rows.Close()
				return err
			}
			specs[c.ID] = spec
			out = append(out, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for i := range out {
			if err := q.take(ctx, tx, &out[i], specs[out[i].ID], now); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// AddDuty stores the row of a task the product ships under a fixed key, once ever: a removed one is not made again. spec is its schedule text.
func (q ScheduleQueue) AddDuty(ctx context.Context, duty, name, prompt, spec string, now time.Time) error {
	sp, err := schedules.ParseSpec(spec)
	if err != nil {
		return err
	}
	_, err = q.DB.Exec(ctx, `INSERT INTO ao.schedules(name, prompt, spec, enabled, next_run_at, created_by, duty)
		SELECT $2, $3, $4, true, $5, u.id, $1 FROM ao.actors u WHERE u.name=$6 AND NOT EXISTS (SELECT 1 FROM ao.schedules s WHERE s.duty=$1)
		ON CONFLICT DO NOTHING`, duty, name, prompt, sp.String(), sp.Next(now), deputyOwner)
	return err
}

// take moves one claimed schedule on: its next run, its running mark, and the chat of this firing (made here).
func (q ScheduleQueue) take(ctx context.Context, tx pgx.Tx, c *schedules.Claimed, specText string, now time.Time) error {
	spec, err := schedules.ParseSpec(specText)
	if err != nil { // it was valid when it was saved: it is switched off, so it is not claimed at every tick, and the loop ends it failed
		c.Cannot = "its schedule text cannot be read any more: " + err.Error()
		_, err = tx.Exec(ctx, `UPDATE ao.schedules SET enabled=false, last_run_at=$2, last_status='running', last_note='', last_run_id=NULL WHERE id=$1`, c.ID, now)
		return err
	}
	// each firing is a chat of its own: a fresh workspace, so a fresh session, and the origin on the chat; the schedule's latest is the one with the highest id
	err = tx.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, title, created_by, schedule_id) SELECT a.id, $2, $3, $1 FROM ao.agents a WHERE a.name=$4 AND a.archived_at IS NULL RETURNING id`,
		c.ID, c.Name+" · "+now.UTC().Format("2006-01-02 15:04")+" UTC", c.By, deputyOwner).Scan(&c.ChatID)
	if errors.Is(err, pgx.ErrNoRows) {
		c.Cannot = "there is no " + deputyOwner + " agent to run it"
		err = nil
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE ao.schedules SET next_run_at=$2, last_run_at=$3, last_status='running', last_note='', last_run_id=NULL WHERE id=$1`, c.ID, spec.Next(now), now)
	return err
}

func (q ScheduleQueue) Due(ctx context.Context, now time.Time) (due bool, err error) {
	err = q.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.schedules WHERE enabled AND removed_at IS NULL AND next_run_at <= $1 AND last_status IS DISTINCT FROM 'running')`, now).Scan(&due)
	return due, err
}

func (q ScheduleQueue) Finish(ctx context.Context, id int64, r schedules.Result) (schedules.Finished, error) {
	var f schedules.Finished
	err := pgx.BeginFunc(ctx, q.DB, func(tx pgx.Tx) error {
		var spec string
		var next time.Time
		var runs int
		if err := tx.QueryRow(ctx, `SELECT spec, next_run_at, limit_runs FROM ao.schedules WHERE id=$1 FOR UPDATE`, id).Scan(&spec, &next, &runs); err != nil {
			return err
		}
		status, note := r.Status, r.Note
		if !r.Limited {
			runs = 0
		} else {
			if !next.After(r.At) { // its next time passed while it ran
				sp, err := schedules.ParseSpec(spec)
				if err != nil {
					return err
				}
				next = sp.Next(r.At)
			}
			if runs++; runs < deputyLimitRuns {
				status = schedules.Interrupted
				if r.Retry.Before(next) {
					next = r.Retry
				}
			} else {
				runs, status = 0, schedules.Failed
				note = fmt.Sprintf("%d runs in a row ended on the model's limit; it runs again at its next time", deputyLimitRuns)
			}
		}
		f.Status = status
		return tx.QueryRow(ctx, `UPDATE ao.schedules SET last_status=$2, last_note=$3, last_run_id=NULLIF($4::bigint,0), next_run_at=$5, limit_runs=$6,
				fail_streak = CASE $2 WHEN 'failed' THEN fail_streak+1 WHEN 'ok' THEN 0 ELSE fail_streak END
			WHERE id=$1 RETURNING name, fail_streak`, id, status, note, r.RunID, next, runs).Scan(&f.Name, &f.Streak)
	})
	if err != nil {
		return f, fmt.Errorf("schedule %d: %w", id, err)
	}
	return f, nil
}

func (q ScheduleQueue) Recover(ctx context.Context) (int, error) {
	tag, err := q.DB.Exec(ctx, `UPDATE ao.schedules SET last_status='interrupted', last_note='the app restarted while it ran', limit_runs=0 WHERE last_status='running'`)
	return int(tag.RowsAffected()), err
}
