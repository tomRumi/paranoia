// Package basecache keeps each project's shared build cache (PAR-180): it chooses the base a run starts on, fills new bases, and removes what nobody uses any more.
package basecache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/launcher"
)

// dirName is the directory of the bases in the run directory: <run dir>/buildcache/<project id>/<base id>/<folder number>.
const dirName = "buildcache"

// layerLock is the advisory lock between choosing a base (shared) and removing bases and layers (exclusive): what Clean was told stays true until it has deleted.
const layerLock = 727005

func projectDir(runDir string, project int64) string {
	return filepath.Join(runDir, dirName, strconv.FormatInt(project, 10))
}

func baseDir(runDir string, project, id int64) string {
	return filepath.Join(projectDir(runDir, project), strconv.FormatInt(id, 10))
}

// Choose is launcher.Walls.Base: the newest published base of the run's image and folder list, recorded on the run so that it is not removed while the run is starting or
// running. A choice already recorded is kept while that base is there. nil: the run starts without a cache.
func Choose(ctx context.Context, pool *pgxpool.Pool, runDir, runKey, image string) (*launcher.Base, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var run, project int64
	var chosen *int64
	var folders []string
	err = tx.QueryRow(ctx, `SELECT r.id, r.project_id, r.cache_base_id, ev.cache_folders FROM ao.runs r JOIN ao.env_versions ev ON ev.id=r.env_version_id
		WHERE r.run_key=$1 AND r.project_id IS NOT NULL AND cardinality(ev.cache_folders)>0`, runKey).Scan(&run, &project, &chosen, &folders)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// a slow deletion must not use up the start step's time: the run then starts without a cache
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '3s'`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, layerLock); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id FROM ao.build_bases WHERE project_id=$1 AND image=$2 AND folders=$3 AND state='ready' AND removed_at IS NULL
		ORDER BY id=coalesce($4::bigint,0) DESC, id DESC`, project, image, folders, chosen)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	var base *launcher.Base
	for _, id := range ids {
		if dir := baseDir(runDir, project, id); whole(dir, len(folders)) {
			base = &launcher.Base{ID: id, Dir: dir, Folders: folders}
			break
		}
	}
	var record *int64
	if base != nil {
		record = &base.ID
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.runs SET cache_base_id=$2 WHERE id=$1`, run, record); err != nil {
		return nil, err
	}
	return base, tx.Commit(ctx)
}

// whole says whether every folder of a base is on disk.
func whole(dir string, folders int) bool {
	for i := range folders {
		if fi, err := os.Lstat(filepath.Join(dir, strconv.Itoa(i))); err != nil || !fi.IsDir() {
			return false
		}
	}
	return true
}
