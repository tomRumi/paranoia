package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/store"
)

// janitorCmd: `ao janitor [--dry-run]` finds what a crash left behind and, without --dry-run, removes it. Containers: the engine's own janitor rule (pkg/engine/janitor.go, the one the
// loop runs every 30 s; it is asked, not restated here), with its dry run. Run networks (older than ten minutes, with no container) and the egress lists no network owns: the launcher's
// sweep.
func janitorCmd(ctx context.Context, args []string) int {
	dry, minAge, ok := janitorArgs(args)
	if !ok {
		fmt.Fprintln(os.Stderr, "usage: ao janitor [--dry-run] [--min-age=10m]")
		return 2
	}
	pool, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "janitor:", err)
		return 1
	}
	defer pool.Close()
	w := newWalls(pool, envOr("AO_RUNDIR", "/srv/ao_app/runs"), envOr("AO_INSTANCE", "ao"))
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	inv, err := w.Inventory(cctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "janitor:", err)
		return 1
	}
	fmt.Printf("containers of instance %s: %d\n", w.Instance, len(inv))
	for _, c := range inv {
		var st string
		if pool.QueryRow(cctx, `SELECT status FROM ao.runs WHERE container_name=$1`, c.Name).Scan(&st) != nil {
			st = "no run"
		}
		fmt.Printf("  %s  %s  run: %s\n", c.Name, c.Status, st)
	}
	eng, err := engine.New(pool, engine.Deps{Launcher: w}, engine.Config{Instance: w.Instance})
	if err != nil {
		fmt.Fprintln(os.Stderr, "janitor:", err)
		return 1
	}
	acts, err := eng.Janitor(cctx, dry)
	if err != nil {
		fmt.Fprintln(os.Stderr, "janitor:", err)
		return 1
	}
	did := "removed"
	if dry {
		did = "would remove"
	}
	for _, a := range acts {
		fmt.Printf("%s container %s (%s)\n", did, a.Container, a.Why)
	}
	if len(acts) == 0 {
		fmt.Println("no container to remove")
	}
	c := &cleaner{pool: pool, w: w, runDir: envOr("AO_RUNDIR", "/srv/ao_app/runs"), git: gitStore(),
		files: os.Getenv("AO_ARTIFACTS"), builds: os.Getenv("AO_BUILD_DIR")} // only folders that are named: a guessed one may be another install's
	if c.files == "" {
		fmt.Println("stored files not swept: AO_ARTIFACTS is not set")
	}
	if c.builds == "" {
		fmt.Println("build folders not swept for leftovers: AO_BUILD_DIR is not set")
	}
	actx, acancel := context.WithTimeout(ctx, 3*time.Minute) // the clean-up's own time, as serve gives it: the listing above does not use it up
	defer acancel()
	lines, rc := c.all(actx, minAge, dry)
	for _, l := range lines {
		fmt.Println(l)
	}
	return rc
}

func janitorArgs(args []string) (dry bool, minAge time.Duration, ok bool) {
	minAge = 10 * time.Minute
	for _, a := range args {
		switch {
		case a == "--dry-run":
			dry = true
		case strings.HasPrefix(a, "--min-age="):
			d, err := time.ParseDuration(strings.TrimPrefix(a, "--min-age="))
			if err != nil || d < 0 {
				return false, 0, false
			}
			minAge = d
		default:
			return false, 0, false
		}
	}
	return dry, minAge, true
}

// endedCards names (by uid) the cards whose environments are over: Done, and, for a subtask, with its parent Done too (agreement 13: "for children until the parent is Done"). Only the
// workspaces of these cards go to trash (and of those, not the ones untakenWorkspaces holds).
func endedCards(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	return endedCard(ctx, pool, "")
}

// endedCard is endedCards for one card (uid), or for all of them when uid is empty.
func endedCard(ctx context.Context, pool *pgxpool.Pool, uid string) ([]string, error) {
	rows, err := pool.Query(ctx, `SELECT c.uid::text FROM ao.cards c LEFT JOIN ao.cards p ON p.id=c.parent_card_id WHERE c.state='done' AND (p.id IS NULL OR p.state='done') AND ($1='' OR c.uid::text=$1)`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var uids []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		uids = append(uids, u)
	}
	return uids, rows.Err()
}

// mergedCards names (by uid) the Done cards, or the one card uid, whose work is all on the code host: a publish that recorded its merge commit (a publish marked done by hand records none),
// and no rw run started after it.
func mergedCards(ctx context.Context, pool *pgxpool.Pool, uid string) ([]string, error) {
	rows, err := pool.Query(ctx, `SELECT c.uid::text FROM ao.cards c WHERE c.state='done' AND ($1='' OR c.uid::text=$1) AND EXISTS (
		SELECT 1 FROM ao.effects f WHERE f.card_id=c.id AND f.kind='publish' AND f.status='done' AND f.output->>'sha' <> ''
		AND NOT EXISTS (SELECT 1 FROM ao.runs r WHERE r.card_id=c.id AND r.mode='rw' AND r.started_at > f.ended_at))`, uid)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// untakenWorkspaces names the workspaces (directory names) whose last started rw run did not end with its work taken back into the project's repository (runs.work_back_at, set by the engine
// when it ends a run whose container exited). Such a workspace may hold a commit the repository does not have. The last run counts because a take-back sends the whole branch.
func untakenWorkspaces(ctx context.Context, pool *pgxpool.Pool) (map[string]bool, error) {
	rows, err := pool.Query(ctx, `SELECT uid, name FROM (
			SELECT DISTINCT ON (r.card_id, r.agent_id) c.uid::text AS uid, a.name, r.work_back_at FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id JOIN ao.agents a ON a.id=r.agent_id
			WHERE r.mode='rw' AND r.started_at IS NOT NULL ORDER BY r.card_id, r.agent_id, r.id DESC) last WHERE work_back_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]bool{}
	for rows.Next() {
		var uid, agent string
		if err := rows.Scan(&uid, &agent); err != nil {
			return nil, err
		}
		m[launcher.WorkspaceName(uid, agent)] = true
	}
	return m, rows.Err()
}
