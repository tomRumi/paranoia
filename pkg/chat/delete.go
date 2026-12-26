package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Delete deletes the user's session with what was said in it. The records of its runs stay (who, when, what it cost, how it ended); their words, logs and tool calls go.
func (c *Chats) Delete(ctx context.Context, chatID, by int64) error {
	if err := c.mine(ctx, chatID, by); err != nil {
		return err
	}
	if err := c.end(ctx, chatID, by, "button"); err != nil {
		return err
	}
	c.finish(context.WithoutCancel(ctx), chatID)
	if c.Research != nil {
		if err := c.Research.End(ctx, chatID, "the session was deleted"); err != nil {
			return err
		}
	}
	return c.remove(ctx, chatID, by, 0)
}

// sessionRuns are the runs of a session ($1), those of its research included; they are found through the runs that asked.
const sessionRuns = `SELECT id, container_name, status FROM ao.runs WHERE chat_id=$1
	UNION SELECT rr.id, rr.container_name, rr.status FROM ao.runs rr JOIN ao.runs c ON rr.run_key LIKE 'research:' || c.id || ':%' WHERE c.chat_id=$1`

// removeContainers removes the containers the session's ended runs still have (a stopped one has a grace time): while one lives it can write what was said again.
func (c *Chats) removeContainers(ctx context.Context, chatID int64) error {
	rows, err := c.R.DB.Query(ctx, `SELECT container_name FROM (`+sessionRuns+`) s WHERE status NOT IN ('starting','running')`, chatID)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(names) == 0 {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, removeBound)
	defer cancel()
	there, err := c.R.L.Inventory(rctx)
	if err != nil {
		return fmt.Errorf("the session is not deleted: whether its containers are gone cannot be seen (%w); press Delete again", err)
	}
	for _, i := range there {
		if !slices.Contains(names, i.Name) {
			continue
		}
		if err := c.R.L.Remove(rctx, i.Name); err != nil {
			return fmt.Errorf("the session is not deleted: a container of it could not be removed (%w); press Delete again", err)
		}
	}
	return nil
}

// remove deletes an ended session, for the person and for the timer: its row goes only when every end function has succeeded. expired is the timer's: the days after its end a
// session is kept. The timer never ends a session here, and leaves one that was opened again since it listed it.
func (c *Chats) remove(ctx context.Context, chatID, by, expired int64) error {
	if err := c.removeContainers(ctx, chatID); err != nil {
		return err
	}
	tx, err := c.R.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var ended, past bool
	var left []string
	// the full lock: from here no message, run or held write of this session is made
	err = tx.QueryRow(ctx, `SELECT ended_at IS NOT NULL, coalesce(ended_at < now() - make_interval(days => $2::int), false), ending FROM ao.chats WHERE id=$1 FOR UPDATE`,
		chatID, expired).Scan(&ended, &past, &left)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotYours
	case err != nil:
		return err
	case expired > 0 && !past:
		return nil
	case !ended:
		return fmt.Errorf("a message was written into this session just now, which opened it again: it was not deleted")
	case len(left) > 0:
		return fmt.Errorf("the session ended but is not deleted yet: %v has not succeeded; it is tried again every few minutes, then press Delete again", left)
	}
	var work bool
	if err := tx.QueryRow(ctx, busy, chatID).Scan(&work); err != nil {
		return err
	}
	if !work { // the run that is deciding its memory notes has a copy of them
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.runs r JOIN ao.chats d ON d.id=r.chat_id WHERE d.notes_of=$1 AND r.status IN ('starting','running'))`, chatID).Scan(&work); err != nil {
			return err
		}
	}
	if work {
		return ErrBusy
	}
	if err := Forget(ctx, tx, chatID); err != nil {
		return err
	}
	if err := history(ctx, tx, chatID, by, "chat.deleted", "deleted with what was said in it"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM ao.chats WHERE id=$1`, chatID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	// the session is deleted: a picture's file that cannot be moved stays queued (ao.file_trash, tried again by Tick) and does not make the delete fail
	if err := c.trashFiles(context.WithoutCancel(ctx)); err != nil {
		log.Printf("chat: session %d is deleted, but a picture's file was not moved to the trash: %v", chatID, err)
	}
	return nil
}

// Forget removes what was said in a session, before its row goes: its runs' words, log, tool calls and refused web addresses, its messages and pictures. A project's delete calls it too.
func Forget(ctx context.Context, tx pgx.Tx, chatID int64) error {
	// the chats that decided its memory notes hold a copy of them: they go with it
	copies, err := tx.Query(ctx, `SELECT id FROM ao.chats WHERE notes_of=$1 ORDER BY id FOR UPDATE`, chatID)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(copies, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := Forget(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM ao.chats WHERE id=$1`, id); err != nil {
			return err
		}
	}
	// before the session's row (and with it the runs' chat_id) goes
	rows, err := tx.Query(ctx, `SELECT id FROM (`+sessionRuns+`) s`, chatID)
	if err != nil {
		return err
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	if err := clearRuns(ctx, tx, runs, "what it said was deleted with its session"); err != nil {
		return err
	}
	return dropPictures(ctx, tx, chatID)
}

// ForgetCardResearch removes what the research of a project's cards said, before the project's rows go: those runs are no run of the project, so its cascade leaves them.
func ForgetCardResearch(ctx context.Context, tx pgx.Tx, projectID int64) error {
	rows, err := tx.Query(ctx, `SELECT rr.id FROM ao.runs rr JOIN ao.runs c ON rr.run_key LIKE 'research:' || c.id || ':c%' WHERE c.project_id=$1`, projectID)
	if err != nil {
		return err
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	return clearRuns(ctx, tx, runs, "what it said was deleted with its project")
}

// clearRuns removes the words, log, tool calls and check commands of the runs; why becomes the reason of one that did not end ok.
func clearRuns(ctx context.Context, tx pgx.Tx, runs []int64, why string) error {
	// the mark first: the log collector reads it under this row lock, so no line is collected after the lines are deleted
	if _, err := tx.Exec(ctx, `UPDATE ao.runs SET log_deleted_at=now(), result=NULL, recall_md=NULL, plan=NULL, received=NULL, grant_json=NULL, stop_reason=NULL,
		reason=CASE WHEN status='ok' THEN NULL ELSE $2 END WHERE id=ANY($1)`, runs, why); err != nil {
		return err
	}
	for _, q := range []string{`DELETE FROM ao.log_lines WHERE run_id=ANY($1)`, `DELETE FROM ao.tool_calls WHERE run_id=ANY($1)`, `DELETE FROM ao.egress_refusals WHERE run_id=ANY($1)`,
		`DELETE FROM ao.run_checks WHERE run_id=ANY($1)`} {
		if _, err := tx.Exec(ctx, q, runs); err != nil {
			return err
		}
	}
	return nil
}

// dropPictures deletes the session's messages and then the stored pictures nothing else uses, and queues their files for the trash.
func dropPictures(ctx context.Context, tx pgx.Tx, chatID int64) error {
	rows, err := tx.Query(ctx, `SELECT DISTINCT p.artifact_id FROM ao.message_attachments p JOIN ao.messages m ON m.id=p.message_id WHERE m.chat_id=$1`, chatID)
	if err != nil {
		return err
	}
	arts, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM ao.messages WHERE chat_id=$1`, chatID); err != nil {
		return err
	}
	for _, id := range arts {
		var sum string
		if err := tx.QueryRow(ctx, `SELECT sha256 FROM ao.artifacts WHERE id=$1 FOR UPDATE`, id).Scan(&sum); err != nil {
			return err
		}
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.message_attachments WHERE artifact_id=$1) OR EXISTS (SELECT 1 FROM ao.evidence WHERE artifact_id=$1)
			OR EXISTS (SELECT 1 FROM ao.agent_sessions WHERE transcript_artifact_id=$1)`, id).Scan(&used); err != nil {
			return err
		}
		if used {
			continue
		}
		if _, err := tx.Exec(ctx, `DELETE FROM ao.artifacts WHERE id=$1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ao.file_trash(sha256) VALUES ($1) ON CONFLICT DO NOTHING`, sum); err != nil {
			return err
		}
	}
	return nil
}

// trashFiles moves the queued files to <RunDir>/trash/<date>/, which the janitor wipes after the trash time. A file that was stored again meanwhile stays.
func (c *Chats) trashFiles(ctx context.Context) error {
	if c.Files == nil {
		return nil
	}
	c.pictures.Lock()
	defer c.pictures.Unlock()
	rows, err := c.R.DB.Query(ctx, `SELECT f.sha256, EXISTS (SELECT 1 FROM ao.artifacts a WHERE a.sha256=f.sha256) FROM ao.file_trash f`)
	if err != nil {
		return err
	}
	type file struct {
		Sum  string
		Used bool
	}
	files, err := pgx.CollectRows(rows, pgx.RowToStructByPos[file])
	if err != nil {
		return err
	}
	dir := filepath.Join(c.R.RunDir, "trash", time.Now().UTC().Format("2006-01-02"))
	var errs []error
	for _, f := range files {
		if !f.Used {
			if err := moveFile(c.Files.Path(f.Sum), dir, "picture-"+f.Sum); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if _, err := c.R.DB.Exec(ctx, `DELETE FROM ao.file_trash WHERE sha256=$1`, f.Sum); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// moveFile moves path into dir under name; over another file system it copies and removes. A file that is gone is moved already.
func moveFile(path, dir, name string) error {
	in, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	to := filepath.Join(dir, name)
	if os.Rename(path, to) == nil {
		return nil
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	return os.Remove(path)
}
