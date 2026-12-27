// Package record is who decided each note of a project's memory (PAR-232, ao.memory_record). The memory service records no verifier, so this is the one record of the owner's word: an
// answer given for the owner rests on a note only when this says the owner verified it. A note without a row is no ground.
package record

import (
	"context"
	"path"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/memory"
)

// The states of a row and who set it.
const (
	Offered  = "offered" // handed to a deciding run that has not said yet
	Verified = "verified"
	Left     = "left" // the deputy-owner left it unverified
	Retired  = "retired"
	Merged   = "merged" // the service put its text into a wiki page and deleted the note

	Owner  = "owner"
	Deputy = "deputy-owner"
)

// DB is the pool.
type DB interface {
	Begin(context.Context) (pgx.Tx, error)
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Key is the id a note is recorded under: the file's name, which is what the service's curate command calls it (list_memory's id is its path).
func Key(n memory.Note) string { return path.Base(n.ID) }

// Row is what is known of one note.
type Row struct {
	State, Who, Body string
	Stopped          bool // the owner stopped a merged note being ground
}

// Ground says whether the row is the owner's word that stands. active: the note is still in the service's list, not unverified.
func (r Row) Ground(active bool) bool {
	return r.Who == Owner && (r.State == Verified && active || r.State == Merged && !r.Stopped)
}

// Baseline copies, once for a project, the notes that are verified now as the owner's: before it no deputy-owner verified anything, so each of them is the owner's word. list answers every
// note of the project; when it fails nothing is stored, and the copy is made at a later call. Every path on which the deputy-owner verifies calls this first.
func Baseline(ctx context.Context, db DB, project int64, list func(context.Context) ([]memory.Note, error)) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	// the row is the mark, and its lock holds a second caller until the copy is in
	tag, err := tx.Exec(ctx, `INSERT INTO ao.memory_baseline(project_id) VALUES ($1) ON CONFLICT DO NOTHING`, project)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	notes, err := list(ctx)
	if err != nil {
		return err
	}
	for _, n := range notes {
		if n.Status == "unverified" {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ao.memory_record(project_id, note, state, who, body) VALUES ($1,$2,'verified','owner',$3) ON CONFLICT DO NOTHING`, project, Key(n), n.Text); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ByOwner records what the owner did with a note; it takes the place of whatever was there.
func ByOwner(ctx context.Context, db DB, project int64, note, state, body string) error {
	_, err := db.Exec(ctx, `INSERT INTO ao.memory_record(project_id, note, state, who, body) VALUES ($1,$2,$3,'owner',$4)
		ON CONFLICT (project_id, note) DO UPDATE SET state=$3, who='owner', body=CASE WHEN $4='' THEN ao.memory_record.body ELSE $4 END, chat_id=NULL, stopped_at=NULL, at=now()`, project, note, state, body)
	return err
}

// Stop ends a merged note being ground (the wiki keeps its text); false when the project has no such merged note of the owner's.
func Stop(ctx context.Context, db DB, project int64, note string) (bool, error) {
	tag, err := db.Exec(ctx, `UPDATE ao.memory_record SET stopped_at=now() WHERE project_id=$1 AND note=$2 AND state='merged' AND who='owner' AND stopped_at IS NULL`, project, note)
	return tag.RowsAffected() == 1, err
}

// Of reads a project's rows by note.
func Of(ctx context.Context, db DB, project int64) (map[string]Row, error) {
	rows, err := db.Query(ctx, `SELECT note, state, who, body, stopped_at IS NOT NULL FROM ao.memory_record WHERE project_id=$1`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Row{}
	for rows.Next() {
		var note string
		var r Row
		if err := rows.Scan(&note, &r.State, &r.Who, &r.Body, &r.Stopped); err != nil {
			return nil, err
		}
		out[note] = r
	}
	return out, rows.Err()
}

// Settle looks at the notes that were handed to the service to merge and writes what became of them, by what the service lists now (not by its report): a note still listed was not
// merged; one that is gone was merged, unless the owner retired it. A row keeps who verified it. list answers every note of the project. It returns how many are merged.
func Settle(ctx context.Context, db DB, project int64, list []memory.Note) (merged int, err error) {
	rows, err := db.Query(ctx, `SELECT note FROM ao.memory_submit WHERE project_id=$1`, project)
	if err != nil {
		return 0, err
	}
	sent, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(sent) == 0 {
		return 0, err
	}
	listed := map[string]bool{}
	for _, n := range list {
		listed[Key(n)] = true
	}
	for _, note := range sent {
		if !listed[note] {
			var retired bool
			if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.memory_record WHERE project_id=$1 AND note=$2 AND state='retired')`, project, note).Scan(&retired); err != nil {
				return merged, err
			}
			if !retired {
				merged++
				if _, err := db.Exec(ctx, `UPDATE ao.memory_record SET state='merged', at=now() WHERE project_id=$1 AND note=$2`, project, note); err != nil {
					return merged, err
				}
			}
		}
		if _, err := db.Exec(ctx, `DELETE FROM ao.memory_submit WHERE project_id=$1 AND note=$2`, project, note); err != nil {
			return merged, err
		}
	}
	return merged, nil
}
