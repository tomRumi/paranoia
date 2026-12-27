package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/store"
)

// cleaner is the app's one cleanup (owner rule 2026-11-23: a card is Done only when what it made is gone). The engine runs it on a cadence and the moment a card reaches Done
// (engine.Deps.Sweep); `ao janitor` runs the same code by hand. What it clears: run networks and tool credentials a crash left, the workspaces of Done cards (their caches deleted at once, the rest to trash, wiped after 14 days, or sooner when the disk is nearly full: trash.go; in trash, the .git directories of merged cards deleted),
// the refs a refused push left of Done cards, the config of every ended run (its inbox and outbox stay while the card or chat exists), the run directories and workspaces of deleted cards and chats (to trash, wiped like the rest), and project images that are
// neither pinned nor the one before, what deleted projects left (images and build folders of no build, their git copies) and the stored files nothing refers to (to trash). Containers are the engine's own janitor (pkg/engine/janitor.go), which `ao janitor` asks first.
type cleaner struct {
	pool   *pgxpool.Pool
	w      *launcher.Walls
	runDir string
	chat   *launcher.Walls                                   // the chat instance's launcher (its networks are its own); nil: none
	git    *gitsync.Store                                    // the projects' repositories; nil: none
	files  string                                            // the store of evidence and attachment files; "": not swept
	builds string                                            // the image build folders; "": not swept for leftovers
	disk   func(path string) (used, total uint64, err error) // nil: the real disk
}

// The ages a leftover must have: what is being made is not yet in the database.
const (
	orphanImageAge = 10 * time.Minute
	unownedAge     = 24 * time.Hour // git copies and stored files, which go to trash
)

// all runs every sweep once and returns one line per action and 1 if any sweep failed; one that fails does not keep the others from running. minAge is the age a network, a credential
// or a run directory must have (a start makes them just before the container exists). dry only reports.
func (c *cleaner) all(ctx context.Context, minAge time.Duration, dry bool) (lines []string, rc int) {
	verb := "removed"
	if dry {
		verb = "would remove"
	}
	fail := func(err error) {
		fmt.Fprintln(os.Stderr, "cleanup:", err)
		rc = 1
	}
	for _, w := range []*launcher.Walls{c.w, c.chat} {
		if w == nil {
			continue
		}
		gone, err := w.SweepNetworks(ctx, minAge, dry)
		if err != nil {
			fail(err)
		}
		for _, n := range gone {
			kind := "network"
			if strings.HasPrefix(n, "list ") {
				kind = "egress" // "list 10.90.7.list": a list no network owns
			}
			lines = append(lines, fmt.Sprintf("%s %s %s (nothing owns it, older than %s)", verb, kind, n, minAge))
		}
	}
	secs, err := c.w.SweepSecrets(ctx, minAge, dry) // tool credentials whose container is gone (a lost Remove, a crashed launcher)
	if err != nil {
		fail(err)
	}
	for _, n := range secs {
		lines = append(lines, fmt.Sprintf("%s %s (no container, older than %s)", verb, n, minAge))
	}
	l, err := c.dirs(ctx, minAge, dry, "")
	lines = append(lines, l...)
	if err != nil {
		fail(err)
	}
	if ir := imageRunner(c.pool, c.w); ir != nil { // project images: the pinned one and the one before it stay (imagebuild.Runner.Prune)
		imgs, err := ir.Prune(ctx, dry)
		if err != nil {
			fail(err)
		}
		for _, n := range imgs {
			lines = append(lines, fmt.Sprintf("%s project image %s (neither pinned nor the one before)", verb, n))
		}
		ir.Dir = c.builds
		left, err := ir.Orphans(ctx, max(minAge, orphanImageAge), dry)
		if err != nil {
			fail(err)
		}
		lines = append(lines, planned(left, dry)...)
	}
	now := time.Now()
	trash := filepath.Join(c.runDir, "trash", now.UTC().Format("2006-01-02"))
	if c.git != nil {
		acts, err := c.git.SweepCopies(func() (map[string]bool, error) { return c.projects(ctx) }, trash, unownedAge, now, dry)
		if err != nil {
			fail(err)
		}
		lines = append(lines, planned(acts, dry)...)
	}
	if c.files != "" {
		acts, err := (&store.Cards{DB: c.pool, Files: c.files}).SweepFiles(ctx, trash, unownedAge, now, dry)
		if err != nil {
			fail(err)
		}
		lines = append(lines, planned(acts, dry)...)
	}
	// last: what goes above frees space without cutting the time anything has in trash
	acts, err := c.trashEarly(ctx, dry)
	if err != nil {
		fail(err)
	}
	return append(lines, acts...), rc
}

// planned marks the lines of a dry run as not done.
func planned(lines []string, dry bool) []string {
	if dry {
		for i := range lines {
			lines[i] = "would be: " + lines[i]
		}
	}
	return lines
}

// projects names every project the database knows, the archived ones too.
func (c *cleaner) projects(ctx context.Context) (map[string]bool, error) {
	rows, err := c.pool.Query(ctx, `SELECT slug FROM ao.projects`)
	if err != nil {
		return nil, err
	}
	slugs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, s := range slugs {
		known[s] = true
	}
	return known, nil
}

// sweep is what the engine runs (engine.Deps.Sweep): everything on the cadence (card ""), or one card that has just reached Done. It says what it did on stdout, and why it failed on stderr.
func (c *cleaner) sweep(ctx context.Context, card string) {
	var lines []string
	if card == "" {
		lines, _ = c.all(ctx, 10*time.Minute, false) // a failed sweep says why on stderr (all)
	} else {
		var err error
		if lines, err = c.card(ctx, card); err != nil {
			fmt.Fprintln(os.Stderr, "cleanup:", err)
		}
	}
	for _, l := range lines {
		fmt.Println("serve: cleanup:", l)
	}
}

// card is the sweep of one card that has just reached Done: its own workspaces go to trash and the config of its runs goes, with no grace (it has no run in flight).
func (c *cleaner) card(ctx context.Context, uid string) (lines []string, err error) {
	return c.dirs(ctx, 0, false, uid)
}

// dirs is the sweep of the run directory (runs/): everything under it, or, with a card uid, that card's only.
func (c *cleaner) dirs(ctx context.Context, minAge time.Duration, dry bool, card string) (lines []string, err error) {
	now := time.Now()
	done, err := endedCard(ctx, c.pool, card) // without the list nothing is known to be finished
	if err != nil {
		return nil, fmt.Errorf("the cards that are Done cannot be read: %w", err)
	}
	untaken, err := untakenWorkspaces(ctx, c.pool) // without the record nothing is known to be safe to move
	if err != nil {
		return nil, fmt.Errorf("the take-back record of the workspaces cannot be read: %w", err)
	}
	held, holdErr := c.held(ctx)
	wacts, werr := launcher.SweepWorkspaces(c.runDir, done, untaken, held, now, dry)
	lines = append(lines, wacts...)
	names, known, err := c.runStates(ctx, card)
	if err != nil {
		return lines, fmt.Errorf("the runs cannot be read: %w", err)
	}
	racts, rerr := launcher.SweepRunDirs(c.runDir, names, known, now, minAge, dry)
	lines = append(lines, racts...)
	gacts, gerr := c.keptRefs(ctx, done, dry)
	lines = append(lines, gacts...)
	errs := []error{holdErr, werr, rerr, gerr}
	merged, err := mergedCards(ctx, c.pool, card) // without the record no .git is known to be on the code host
	if err != nil {
		return lines, fmt.Errorf("the cards that are merged cannot be read: %w", err)
	}
	if card == "" { // what belongs to no card or chat that exists is the whole-box sweep's
		folders, err := launcher.WorkspaceNames(c.runDir) // before the owners: a workspace made in between is never taken for an orphan
		if err != nil {
			return lines, fmt.Errorf("the run directory cannot be listed: %w", err)
		}
		o, err := c.owners(ctx)
		if err != nil {
			return lines, fmt.Errorf("the owners of the workspaces cannot be read: %w", err)
		}
		oacts, oerr := launcher.SweepOwnerlessWorkspaces(c.runDir, folders, o, held, now, dry)
		lines = append(lines, oacts...)
		errs = append(errs, oerr)
	}
	// last: what the sweeps above moved to trash is in it now
	mergedActs, merr := launcher.SweepGitDirs(c.runDir, merged, dry)
	lines = append(lines, mergedActs...)
	errs = append(errs, merr)
	for _, e := range errs {
		if e != nil {
			err = e
		}
	}
	return lines, err
}

// held says which workspaces a container still holds. When podman cannot say, every one counts as held: nothing is deleted on a guess.
func (c *cleaner) held(ctx context.Context) (func(ws string) bool, error) {
	if c.w == nil {
		return nil, nil
	}
	h, err := c.w.Holders(ctx)
	if err != nil {
		return func(string) bool { return true }, fmt.Errorf("which workspaces a container holds cannot be read, so none is cleared: %w", err)
	}
	return func(ws string) bool { return h.Workspaces[ws] }, nil
}

// keptRefs drops what a Done card's refused push left in its project's repository (gitsync.Store.TakeBack).
func (c *cleaner) keptRefs(ctx context.Context, done []string, dry bool) (lines []string, err error) {
	if c.git == nil {
		return nil, nil
	}
	rows, err := c.pool.Query(ctx, `SELECT p.slug, p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.uid::text = ANY($1)`, done)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cards := map[string]map[string]bool{} // project, card key
	for rows.Next() {
		var slug, key string
		if err := rows.Scan(&slug, &key); err != nil {
			return nil, err
		}
		if cards[slug] == nil {
			cards[slug] = map[string]bool{}
		}
		cards[slug][key] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	verb := "removed"
	if dry {
		verb = "would remove"
	}
	for slug, keys := range cards {
		gone, ferr := c.git.Forget(ctx, slug, keys, dry)
		for _, ref := range gone {
			lines = append(lines, fmt.Sprintf("%s %s of project %s (the card is Done)", verb, ref, slug))
		}
		if ferr != nil {
			err = ferr
		}
	}
	return lines, err
}

// runStates names the run directories to look at and what the database says of each: the run directories of runDir, or of one card's runs.
func (c *cleaner) runStates(ctx context.Context, card string) ([]string, map[string]launcher.RunState, error) {
	var names []string
	if card == "" {
		names = launcher.RunDirNames(c.runDir)
	}
	rows, err := c.pool.Query(ctx, `SELECT r.container_name, r.status NOT IN ('starting','running'), coalesce(r.ended_at, 'epoch'::timestamptz), r.log_deleted_at IS NOT NULL
		FROM ao.runs r LEFT JOIN ao.cards c ON c.id=r.card_id WHERE ($1='' AND r.container_name = ANY($2)) OR ($1<>'' AND c.uid::text=$1)`, card, names)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	known := map[string]launcher.RunState{}
	for rows.Next() {
		var n string
		var st launcher.RunState
		if err := rows.Scan(&n, &st.Ended, &st.EndedAt, &st.Deleted); err != nil {
			return nil, nil, err
		}
		known[n] = st
		if card != "" {
			names = append(names, n)
		}
	}
	return names, known, rows.Err()
}

// owners reads who exists: every card and chat, the Done cards, and the cards with a check running.
func (c *cleaner) owners(ctx context.Context) (launcher.Owners, error) {
	o := launcher.Owners{Cards: map[string]bool{}, Chats: map[string]bool{}, Done: map[string]bool{}, Busy: map[string]bool{}}
	set := func(m map[string]bool, q string) error {
		rows, err := c.pool.Query(ctx, q)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			m[s] = true
		}
		return rows.Err()
	}
	if err := set(o.Cards, `SELECT uid::text FROM ao.cards`); err != nil {
		return o, err
	}
	if err := set(o.Chats, `SELECT id::text FROM ao.chats`); err != nil {
		return o, err
	}
	done, err := endedCards(ctx, c.pool)
	if err != nil {
		return o, err
	}
	for _, u := range done {
		o.Done[u] = true
	}
	err = set(o.Busy, `SELECT split_part(run_key, ':', 2) FROM ao.runs WHERE kind='check' AND status IN ('starting','running')`)
	return o, err
}
