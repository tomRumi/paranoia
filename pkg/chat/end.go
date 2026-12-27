package chat

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/progress"
)

// The Limits rows of a session's end: after how many hours without a message an open session ends, and how many days after its end it is deleted. 0: never.
const (
	IdleEndSetting     = "session_idle_hours"
	DefaultIdleEnd     = 24
	DeleteAfterSetting = "session_delete_days"
	DefaultDeleteAfter = 30
)

// endBound is how long one end function may take; a slower one has failed and is tried again.
const endBound = time.Minute

// Ender is a function called at every end of a session, to take back what the session was given. It may be called again after a failure, so it must be safe to repeat.
type Ender struct {
	Name string // stable: a session remembers by name what has not succeeded
	Do   func(ctx context.Context, chatID int64) error
}

// ErrBusy is a session with work under way, which is neither ended nor deleted.
var ErrBusy = errors.New("an answer, a research or a confirmed write is still under way in this session: stop it first")

// busy is true for a session ($1) with a message nothing has ended, a live run, a live research run, a held write being carried out or a kept memory note being written.
const busy = `SELECT EXISTS (SELECT 1 FROM ao.messages m WHERE m.chat_id=$1 AND m.role='user' AND NOT EXISTS (SELECT 1 FROM ao.messages n WHERE n.reply_to=m.id))
	OR EXISTS (SELECT 1 FROM ao.runs WHERE chat_id=$1 AND status IN ('starting','running'))
	OR EXISTS (SELECT 1 FROM ao.runs rr JOIN ao.runs c ON rr.run_key LIKE 'research:' || c.id || ':%' WHERE c.chat_id=$1 AND rr.status IN ('starting','running'))
	OR EXISTS (SELECT 1 FROM ao.proposals WHERE chat_id=$1 AND status IN ('running','sending'))`

// idleSince is true for a session (ch) with nothing written into it for $1 hours.
const idleSince = `greatest(ch.created_at, (SELECT max(m.created_at) FROM ao.messages m WHERE m.chat_id=ch.id)) < now() - make_interval(hours => $1::int)`

// Busy says whether work is under way in the session.
func (c *Chats) Busy(ctx context.Context, chatID int64) (bool, error) {
	var b bool
	err := c.R.DB.QueryRow(ctx, busy, chatID).Scan(&b)
	return b, err
}

// Researching says whether a research of the session is still running.
func (c *Chats) Researching(ctx context.Context, chatID int64) (bool, error) {
	var b bool
	err := c.R.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.runs rr JOIN ao.runs c ON rr.run_key LIKE 'research:' || c.id || ':%' WHERE c.chat_id=$1 AND rr.status IN ('starting','running'))`, chatID).Scan(&b)
	return b, err
}

// End ends the user's session on their word (the End session button).
func (c *Chats) End(ctx context.Context, chatID, by int64) error {
	if err := c.mine(ctx, chatID, by); err != nil {
		return err
	}
	return c.end(ctx, chatID, by, "button")
}

// end is the one way a session ends: in one transaction it is recorded and the writes still waiting are dropped; then the end functions are called. A second end does nothing, and
// the timer's end (idle) does nothing to a session that was written into since the timer listed it.
func (c *Chats) end(ctx context.Context, chatID, by int64, why string) error {
	names := []string{}
	for _, e := range c.OnEnd {
		names = append(names, e.Name)
	}
	ended, hours := false, c.setting(ctx, IdleEndSetting, DefaultIdleEnd)
	err := c.inChat(ctx, chatID, func(tx pgx.Tx) error {
		var already, work bool
		if err := tx.QueryRow(ctx, `SELECT ended_at IS NOT NULL FROM ao.chats WHERE id=$1`, chatID).Scan(&already); err != nil || already {
			return err
		}
		if why == "idle" { // asked again under the row lock
			var idle bool
			if err := tx.QueryRow(ctx, `SELECT `+idleSince+` FROM ao.chats ch WHERE ch.id=$2`, hours, chatID).Scan(&idle); err != nil || !idle || hours == 0 {
				return err
			}
		}
		if err := tx.QueryRow(ctx, busy, chatID).Scan(&work); err != nil {
			return err
		}
		if work {
			return ErrBusy
		}
		var pressed any
		if why == "button" {
			pressed = by
		}
		if _, err := tx.Exec(ctx, `UPDATE ao.chats SET ended_at=now(), ended_why=$2, ended_by=$3, ending=$4 WHERE id=$1`, chatID, why, pressed, names); err != nil {
			return err
		}
		dropped, err := tx.Exec(ctx, `UPDATE ao.proposals SET status='dropped', result='the session ended before it was decided', decided_by=$2, decided_at=now() WHERE chat_id=$1 AND status='pending'`, chatID, by)
		if err != nil {
			return err
		}
		if n := dropped.RowsAffected(); n > 0 {
			if _, err := tx.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, created_by) SELECT id, 'system', $2, agent_id FROM ao.chats WHERE id=$1`, chatID,
				fmt.Sprintf("Held writes dropped because the session ended: %d. Nothing was done.", n)); err != nil {
				return err
			}
		}
		ended = true
		return history(ctx, tx, chatID, by, "chat.ended", "ended ("+why+")")
	})
	if err != nil || !ended {
		return err
	}
	c.finish(context.WithoutCancel(ctx), chatID)
	return nil
}

// history writes what was done to a session: the agent, the session's number and, when its user gave one, its name. Nothing that was said in it.
func history(ctx context.Context, tx pgx.Tx, chatID, by int64, action, done string) error {
	_, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, summary)
		SELECT $2, 'run', $3, 'Session ' || ch.id || ' with ' || a.name || CASE WHEN ch.title='' THEN '' ELSE ' (' || ch.title || ')' END || ' ' || $4
		FROM ao.chats ch JOIN ao.agents a ON a.id=ch.agent_id WHERE ch.id=$1`, chatID, by, action, done)
	return err
}

// finish calls the end functions that have not succeeded for this end of the session, then removes its research workspace. A failure is logged and stays to be tried again.
func (c *Chats) finish(ctx context.Context, chatID int64) {
	m, _ := c.ending.LoadOrStore(chatID, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	var names []string
	var ended bool
	if err := c.R.DB.QueryRow(ctx, `SELECT ending, ended_at IS NOT NULL FROM ao.chats WHERE id=$1`, chatID).Scan(&names, &ended); err != nil || !ended {
		return
	}
	for _, n := range names {
		i := slices.IndexFunc(c.OnEnd, func(e Ender) bool { return e.Name == n })
		if i >= 0 { // a function this app no longer has leaves nothing to do
			fctx, cancel := context.WithTimeout(ctx, endBound)
			err := c.OnEnd[i].Do(fctx, chatID)
			cancel()
			if err != nil {
				log.Printf("chat: session %d ended, and %s failed (it is tried again): %v", chatID, n, err)
				continue
			}
		}
		if _, err := c.R.DB.Exec(ctx, `UPDATE ao.chats SET ending=array_remove(ending,$2) WHERE id=$1`, chatID, n); err != nil {
			log.Printf("chat: session %d: that %s succeeded is not recorded: %v", chatID, n, err)
		}
	}
	if c.Research != nil {
		if err := c.Research.End(ctx, chatID, "the session ended"); err != nil {
			log.Printf("chat: %v", err)
		}
	}
}

// reopen opens an ended session again for a message being written into it, in that transaction. While an end function has not succeeded it cannot: what the session was given may
// still be there, and a new end would not know.
func reopen(ctx context.Context, tx pgx.Tx, chatID int64) error {
	var ended bool
	var left []string
	if err := tx.QueryRow(ctx, `SELECT ended_at IS NOT NULL, ending FROM ao.chats WHERE id=$1`, chatID).Scan(&ended, &left); err != nil || !ended {
		return err
	}
	if len(left) > 0 {
		return fmt.Errorf("this session ended and is not closed up yet (%s has not succeeded), so it cannot be opened again; it is tried again every few minutes", strings.Join(left, ", "))
	}
	_, err := tx.Exec(ctx, `UPDATE ao.chats SET ended_at=NULL, ended_why=NULL, ended_by=NULL WHERE id=$1`, chatID)
	return err
}

// Tick is one round of the sessions' timer: idle sessions end, end functions that failed are called again, sessions ended long enough ago are deleted, and files of deleted
// sessions that are still in place are moved to the trash. by is who the history names: the system.
func (c *Chats) Tick(ctx context.Context) error {
	var system int64
	if err := c.R.DB.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&system); err != nil {
		return err
	}
	var errs []error
	each := func(q string, f func(int64) error, args ...any) {
		rows, err := c.R.DB.Query(ctx, q, args...)
		if err != nil {
			errs = append(errs, err)
			return
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			errs = append(errs, err)
		}
		for _, id := range ids {
			if err := f(id); err != nil && !errors.Is(err, ErrBusy) && !errors.Is(err, ErrNotYours) {
				errs = append(errs, fmt.Errorf("session %d: %w", id, err))
			}
		}
	}
	if h := c.setting(ctx, IdleEndSetting, DefaultIdleEnd); h > 0 {
		each(`SELECT ch.id FROM ao.chats ch WHERE ch.schedule_id IS NULL AND ch.ended_at IS NULL
			AND `+idleSince,
			func(id int64) error { return c.end(ctx, id, system, "idle") }, h)
	}
	each(`SELECT id FROM ao.chats WHERE ended_at IS NOT NULL AND (ending <> '{}' OR EXISTS (SELECT 1 FROM ao.research_scratch s WHERE s.chat_id=chats.id AND s.ended_at IS NULL))`,
		func(id int64) error { c.finish(ctx, id); return nil })
	if d := c.days(ctx); d > 0 {
		each(`SELECT id FROM ao.chats WHERE schedule_id IS NULL AND ended_at < now() - make_interval(days => $1::int) AND ending = '{}'
			AND NOT EXISTS (SELECT 1 FROM ao.research_scratch s WHERE s.chat_id=chats.id AND s.ended_at IS NULL)`,
			func(id int64) error { return c.remove(ctx, id, system, d) }, d)
	}
	return errors.Join(append(errs, c.trashFiles(ctx))...)
}

// Watch runs Tick at once and then every pause until ctx ends.
func (c *Chats) Watch(ctx context.Context, pause time.Duration) {
	for {
		if err := c.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("chat: sessions: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

func (c *Chats) days(ctx context.Context) int64 {
	return c.setting(ctx, DeleteAfterSetting, DefaultDeleteAfter)
}

// setting reads a whole-number Limits row where 0 means never; a missing or unusable one is the default.
func (c *Chats) setting(ctx context.Context, key string, def int64) int64 {
	var n int64
	if err := c.R.DB.QueryRow(ctx, `SELECT (value#>>'{}')::bigint FROM ao.settings WHERE key=$1`, key).Scan(&n); err != nil || n < 0 {
		return def
	}
	return n
}

// Limit reads a whole-number row of the Limits page for a screen that says what it does; def when it is not set.
func (c *Chats) Limit(ctx context.Context, key string, def int64) int64 {
	return c.setting(ctx, key, def)
}

// holdToLimits asks the one hung-run rule about a run that has not ended; over says it was ended here. A run whose result is in and that only waits (progress Done) is stopped and marked
// in taken, so that the exit the caller reads next counts as the turn's good end.
func (r *Runner) holdToLimits(ctx context.Context, runID int64, name string, inspected error, taken *bool) (o Outcome, over bool) {
	clean := func(line string) (string, error) { return r.cleanQuote(ctx, runID, line) }
	v, perr := progress.Check(ctx, r.DB, cmp.Or(r.Unit, time.Minute), runID, clean)
	switch {
	case perr != nil: // it could not tell, and the run goes on
	case v.Done && (*taken || inspected != nil): // the stop did not take, or podman does not say: the end removes the container
		return r.end(ctx, runID, name, "ok", "", nil), true
	case v.Done:
		*taken = true
		sctx, cancel := context.WithTimeout(ctx, stopGrace+removeBound)
		defer cancel()
		r.L.Stop(sctx, name, stopGrace)
	case v.Hung:
		why := v.Words
		if inspected != nil {
			said, _ := Cut(Text(inspected.Error()), 160)
			why = "podman does not answer (" + said + "); " + why
		}
		return r.end(ctx, runID, name, "timeout", why, nil), true
	}
	return Outcome{}, false
}
