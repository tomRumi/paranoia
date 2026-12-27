package store

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
)

// ShareFiles holds off the mover of stored files until tx ends. A writer of the artifact store takes it before PlaceFile and commits the file's row in the same tx.
func ShareFiles(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtext('ao.files'))`)
	return err
}

// PlaceFile moves the staged file tmp to its place by content, <files>/<sum[:2]>/<sum>; a file that is there already stays.
func PlaceFile(tmp, files, sum string) error {
	dst := filepath.Join(files, sum[:2], sum)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	return os.Chmod(dst, 0o644)
}

// unused is the artifact row a that no evidence, message or session refers to.
const unused = `NOT EXISTS (SELECT 1 FROM ao.evidence e WHERE e.artifact_id=a.id) AND NOT EXISTS (SELECT 1 FROM ao.message_attachments m WHERE m.artifact_id=a.id)
	AND NOT EXISTS (SELECT 1 FROM ao.agent_sessions s WHERE s.transcript_artifact_id=a.id)`

var hashName = regexp.MustCompile(`^[0-9a-f]{64}$`)

// SweepFiles queues the stored files nothing refers to and that are older than keep (rows of no evidence, message or session, and files with no row), and moves the queue to
// trash. A file that is not named by its hash is left alone. With dry it changes nothing.
func (s *Cards) SweepFiles(ctx context.Context, trash string, keep time.Duration, now time.Time, dry bool) (acts []string, err error) {
	old := now.Add(-keep)
	// the files are listed before the database is read: one stored after the listing is not judged by it
	var files []string
	var errs []error
	dirs, err := os.ReadDir(s.Files)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, d := range dirs {
		if !d.IsDir() || len(d.Name()) != 2 {
			continue
		}
		in, err := os.ReadDir(filepath.Join(s.Files, d.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, f := range in {
			if info, err := f.Info(); err == nil && info.Mode().IsRegular() && hashName.MatchString(f.Name()) && f.Name()[:2] == d.Name() && info.ModTime().Before(old) {
				files = append(files, f.Name())
			}
		}
	}
	const rowless = `SELECT u.sum FROM unnest($1::text[]) u(sum) WHERE NOT EXISTS (SELECT 1 FROM ao.artifacts a WHERE a.sha256=u.sum)`
	if dry {
		rows, err := s.DB.Query(ctx, `SELECT a.sha256 FROM ao.artifacts a WHERE a.created_at<$2 AND `+unused+` UNION `+rowless, files, old)
		if err != nil {
			return nil, err
		}
		sums, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, sum := range sums {
			acts = append(acts, "stored file "+sum+" of nothing to trash")
		}
		return acts, errors.Join(append(errs, err)...)
	}
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('ao.files'))`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `WITH gone AS (DELETE FROM ao.artifacts a WHERE a.created_at<$1 AND `+unused+` RETURNING a.sha256)
			INSERT INTO ao.file_trash(sha256) SELECT sha256 FROM gone ON CONFLICT DO NOTHING`, old); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO ao.file_trash(sha256) `+rowless+` ON CONFLICT DO NOTHING`, files)
		return err
	})
	if err != nil {
		return nil, errors.Join(append(errs, err)...)
	}
	moved, err := s.TrashQueued(ctx, trash)
	for _, sum := range moved {
		acts = append(acts, "stored file "+sum+" of nothing to trash")
	}
	return acts, errors.Join(append(errs, err)...)
}

// TrashQueued moves the queued files into the folder trash and returns their names. A file that was stored again meanwhile stays.
func (s *Cards) TrashQueued(ctx context.Context, trash string) (moved []string, err error) {
	rows, err := s.DB.Query(ctx, `SELECT sha256 FROM ao.file_trash ORDER BY sha256`)
	if err != nil {
		return nil, err
	}
	queue, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, sum := range queue {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		// one lock for each file, so a writer never waits for the whole queue
		err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('ao.files'))`); err != nil {
				return err
			}
			var used bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.artifacts WHERE sha256=$1)`, sum).Scan(&used); err != nil {
				return err
			}
			if !used {
				ok, err := moveFile(s.Path(sum), trash, "file-"+sum)
				if err != nil {
					return err
				}
				if ok {
					moved = append(moved, sum)
				}
			}
			_, err := tx.Exec(ctx, `DELETE FROM ao.file_trash WHERE sha256=$1`, sum)
			return err
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	return moved, errors.Join(errs...)
}

// moveFile moves path into dir under name; over another file system it copies and removes. A file that is gone is moved already.
func moveFile(path, dir, name string) (moved bool, err error) {
	in, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	defer in.Close()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	to := filepath.Join(dir, name)
	if os.Rename(path, to) == nil {
		return true, nil
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return false, err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		return false, err
	}
	return true, os.Remove(path)
}
