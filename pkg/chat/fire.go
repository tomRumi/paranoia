package chat

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Result is how a fired turn ended, read back from the thread: the answer (ok), the system line that ended it (failed), or nothing because the app stopped (interrupted).
type Result struct {
	Status  string // ok, failed or interrupted
	Note    string // in words: what the answer or the system line says
	RunID   int64
	Limited bool // its run failed on the model's limit (harness exit 12)
}

// ErrFired is the answer for a key that was stored before: the turn it started is not started again.
var ErrFired = errors.New("this turn was started before")

// Fire stores the text as a user message of the chat under the key and runs its turn here, to its end, which is what a schedule needs (a person's Send does not wait). The key makes a
// second fire of the same moment start nothing (ErrFired). The result is read from the thread the turn wrote, so what the schedule records is what the chat shows.
func (c *Chats) Fire(ctx context.Context, chatID, by int64, key, text string) (Result, error) {
	id, text, dup, err := c.store(ctx, chatID, by, key, text, nil, nil)
	if dup { // whatever it said then: the turn of this key was started
		return Result{}, ErrFired
	}
	if err != nil {
		return Result{}, err
	}
	c.turn(ctx, chatID, id, "", text)
	var res Result
	var role string
	err = c.R.DB.QueryRow(ctx, `SELECT m.role, m.body, coalesce(m.run_id,0) FROM ao.messages m WHERE m.reply_to=$1 ORDER BY m.id LIMIT 1`, id).Scan(&role, &res.Note, &res.RunID)
	if errors.Is(err, pgx.ErrNoRows) { // no answer and no system line: the app stopped, and Recover ends the message at the next start
		c.R.DB.QueryRow(ctx, `SELECT coalesce(run_id,0) FROM ao.messages WHERE id=$1`, id).Scan(&res.RunID)
		return Result{Status: "interrupted", Note: "the app stopped while it ran", RunID: res.RunID}, nil
	} else if err != nil {
		return Result{}, err
	}
	if role == "agent" {
		res.Status = "ok"
	} else {
		res.Status = "failed"
		// a run a person stopped can carry exit 12 too: only a failed one met the limit
		if err := c.R.DB.QueryRow(ctx, `SELECT coalesce((SELECT status='failed' AND exit_code=12 FROM ao.runs WHERE id=$1), false)`, res.RunID).Scan(&res.Limited); err != nil {
			return Result{}, err
		}
	}
	return res, nil
}
