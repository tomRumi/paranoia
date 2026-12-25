package basecache

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/ready"
)

const (
	FillLimit = 30 * time.Minute
	refillAge = 6 * time.Hour    // a moved main brings a new fill when the last one is at least this old
	recheck   = 15 * time.Minute // how often main is read again when it had not moved
	roomFirst = int64(2) << 30   // the room a first base is assumed to need
)

// Walls is what the builder asks of the launcher (launcher.Walls).
type Walls interface {
	Fill(context.Context, launcher.FillSpec) error
	Probe(context.Context, launcher.FillSpec) error
	RemoveFills(context.Context) error
	Holders(context.Context) (launcher.Holders, error)
}

// CI is the code hosts' record of test runs (ops.CICode).
type CI interface {
	Projects(context.Context) ([]string, error)
	Read(ctx context.Context, slug string, prs bool) (*connector.CIRuns, error)
}

// Builder fills bases, one at a time, and removes what nobody uses.
type Builder struct {
	DB       *pgxpool.Pool
	Walls    Walls
	RunDir   string
	Instance string
	Snapshot func(ctx context.Context, project, work string) error // a checkout of the project's main in work
	CI       CI
	CIStale  func(context.Context) time.Duration // a CI run unfinished for longer is stuck, not going
	DiskUsed func(dir string) (int, error)       // percent
	Free     func(dir string) (int64, error)     // nil: statfs
	CIEvery  time.Duration                       // how often a fill asks whether a test run began; 0: a minute

	checked map[int64]time.Time // when main was last read and found unmoved
}

type target struct {
	project     int64
	slug        string
	version     int
	image       string
	folders     []string
	command     string
	egress      []byte
	memory      string
	cpus        string
	pids        int
	shm         string
	lastID      *int64
	lastState   string
	lastImage   string
	lastFolders []string
	lastCommand string
	lastStarted time.Time
	lastGone    bool // the last base was removed (the setting was off meanwhile)
	readyCommit string
	readyBytes  int64
}

// Run keeps the caches until ctx ends.
func (b *Builder) Run(ctx context.Context) {
	for {
		if err := b.Recover(ctx); err == nil {
			break
		} else {
			log.Printf("basecache: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
	go func() { // its own loop: a long fill must not keep old bases and layers on disk
		for n := 0; ; n++ {
			if err := b.Clean(ctx, n%10 == 0); err != nil && ctx.Err() == nil {
				log.Printf("basecache: cleanup: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(30 * time.Second):
			}
		}
	}()
	for {
		if err := b.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("basecache: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

// Recover ends the fills that a restart left: their containers go, and nothing of them is published.
func (b *Builder) Recover(ctx context.Context) error {
	if err := b.Walls.RemoveFills(ctx); err != nil {
		return err
	}
	rows, err := b.DB.Query(ctx, `SELECT project_id, id FROM ao.build_bases WHERE state='filling'`)
	if err != nil {
		return err
	}
	left, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Project, ID int64 }])
	if err != nil {
		return err
	}
	for _, l := range left {
		if err := b.discard(ctx, l.Project, l.ID); err != nil {
			return err
		}
	}
	return nil
}

// discard forgets a fill that was not finished: not a failure, so it is tried again.
func (b *Builder) discard(ctx context.Context, project, id int64) error {
	if err := b.removeDirs(project, id); err != nil {
		return err
	}
	_, err := b.DB.Exec(ctx, `DELETE FROM ao.build_bases WHERE id=$1`, id)
	return err
}

func (b *Builder) removeDirs(project, id int64) error {
	n := strconv.FormatInt(id, 10)
	return errors.Join(launcher.RemoveTree(projectDir(b.RunDir, project), n), launcher.RemoveTree(projectDir(b.RunDir, project), "tmp-"+n))
}

// removeUnnamed deletes what no row names: the bases of a deleted project, and what a fill left when its row went or was never written. No fill may be going meanwhile:
// it makes its directories before its row, so only Tick calls this.
func (b *Builder) removeUnnamed(ctx context.Context) error {
	root := filepath.Join(b.RunDir, dirName)
	projects, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	rows, err := b.DB.Query(ctx, `SELECT project_id, id FROM ao.build_bases`)
	if err != nil {
		return err
	}
	bases, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Project, ID int64 }])
	if err != nil {
		return err
	}
	named := map[string]bool{}
	for _, x := range bases {
		named[baseDir(b.RunDir, x.Project, x.ID)] = true
	}
	var errs []error
	for _, p := range projects {
		dir := filepath.Join(root, p.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		left := len(entries)
		for _, e := range entries {
			if named[filepath.Join(dir, e.Name())] {
				continue
			}
			if err := launcher.RemoveTree(dir, e.Name()); err != nil {
				errs = append(errs, err)
				continue
			}
			left--
		}
		if left == 0 {
			errs = append(errs, os.Remove(dir))
		}
	}
	return errors.Join(errs...)
}

// Tick removes what no row names, then starts at most one fill and waits for it.
func (b *Builder) Tick(ctx context.Context) error {
	errs := []error{b.removeUnnamed(ctx)}
	targets, err := b.targets(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, t := range targets {
		filled, err := b.consider(ctx, t)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t.slug, err))
		}
		if filled {
			break
		}
	}
	return errors.Join(errs...)
}

// targets are the projects whose environment names folders and a fill command, the longest unfilled first.
func (b *Builder) targets(ctx context.Context) ([]target, error) {
	rows, err := b.DB.Query(ctx, `SELECT p.id, p.slug, ev.version, ev.image_ref, ev.image_digest, ev.cache_folders, ev.cache_command, ev.egress, ev.memory, ev.cpus::text, ev.pids, coalesce(ev.shm,''),
			l.id, coalesce(l.state,''), coalesce(l.image,''), coalesce(l.folders,'{}'), coalesce(l.command,''), coalesce(l.started_at,'epoch'),
			l.state IS NOT DISTINCT FROM 'ready' AND l.removed_at IS NOT NULL,
			coalesce(r.commit_sha,''), coalesce(r.bytes,0)
		FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id JOIN ao.env_versions ev ON ev.id=e.current_version_id
		LEFT JOIN LATERAL (SELECT * FROM ao.build_bases WHERE project_id=p.id AND state<>'filling' ORDER BY id DESC LIMIT 1) l ON true
		LEFT JOIN LATERAL (SELECT * FROM ao.build_bases WHERE project_id=p.id AND state='ready' ORDER BY id DESC LIMIT 1) r ON true
		WHERE p.archived_at IS NULL AND coalesce(ev.image_digest,'')<>'' AND cardinality(ev.cache_folders)>0 AND ev.cache_command<>''
		ORDER BY l.started_at NULLS FIRST, p.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []target
	for rows.Next() {
		var t target
		var ref, digest string
		if err := rows.Scan(&t.project, &t.slug, &t.version, &ref, &digest, &t.folders, &t.command, &t.egress, &t.memory, &t.cpus, &t.pids, &t.shm,
			&t.lastID, &t.lastState, &t.lastImage, &t.lastFolders, &t.lastCommand, &t.lastStarted, &t.lastGone, &t.readyCommit, &t.readyBytes); err != nil {
			return nil, err
		}
		if t.image, err = contract.PinnedImage(ref, digest); err != nil {
			log.Printf("basecache: %s: %v", t.slug, err)
			continue
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (t target) changed() bool {
	return t.lastID == nil || t.lastGone || t.lastImage != t.image || t.lastCommand != t.command || !slices.Equal(t.lastFolders, t.folders)
}

// consider fills t when it is due and nothing forbids it; filled says that a fill ran.
func (b *Builder) consider(ctx context.Context, t target) (filled bool, err error) {
	changed := t.changed()
	if !changed && (time.Since(t.lastStarted) < refillAge || time.Since(b.checked[t.project]) < recheck) {
		return false, nil
	}
	if why, err := b.hold(ctx, t); err != nil || why != "" {
		return false, errors.Join(err, b.note(ctx, t.project, why))
	}
	var id int64
	if err := b.DB.QueryRow(ctx, `SELECT nextval(pg_get_serial_sequence('ao.build_bases','id'))`).Scan(&id); err != nil {
		return false, err
	}
	dir, tmp := baseDir(b.RunDir, t.project, id), filepath.Join(projectDir(b.RunDir, t.project), "tmp-"+strconv.FormatInt(id, 10))
	work, scratch := filepath.Join(tmp, "work"), filepath.Join(tmp, "scratch")
	defer func() {
		if rerr := launcher.RemoveTree(projectDir(b.RunDir, t.project), filepath.Base(tmp)); rerr != nil {
			log.Printf("basecache: %s: %v", t.slug, rerr)
		}
	}()
	for _, d := range []string{work, filepath.Join(scratch, "home")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return false, err
		}
	}
	if err := b.Snapshot(ctx, t.slug, work); err != nil {
		return false, errors.Join(fmt.Errorf("main cannot be read: %w", err), b.note(ctx, t.project, "No fill: main of the repository cannot be read ("+cut.Keep(err.Error())+")."))
	}
	commit := head(work)
	if !changed && t.lastState == "ready" && commit == t.readyCommit {
		if b.checked == nil {
			b.checked = map[int64]time.Time{}
		}
		b.checked[t.project] = time.Now()
		return false, b.note(ctx, t.project, "")
	}
	for i := range t.folders {
		if err := os.MkdirAll(filepath.Join(dir, strconv.Itoa(i)), 0o700); err != nil {
			return false, err
		}
	}
	if _, err := b.DB.Exec(ctx, `INSERT INTO ao.build_bases(id, project_id, env_version, image, folders, command, commit_sha, state) OVERRIDING SYSTEM VALUE VALUES ($1,$2,$3,$4,$5,$6,$7,'filling')`,
		id, t.project, t.version, t.image, t.folders, t.command, commit); err != nil {
		return false, errors.Join(err, b.removeDirs(t.project, id))
	}
	if err := b.note(ctx, t.project, ""); err != nil {
		return false, err
	}
	spec, err := b.spec(t, id, dir, work, scratch)
	if err == nil {
		err = b.fill(ctx, t, spec)
	}
	var waits waiting
	switch {
	case ctx.Err() != nil: // the app is stopping: Recover removes it at the next start
		return true, ctx.Err()
	case errors.As(err, &waits):
		return true, errors.Join(b.discard(ctx, t.project, id), b.note(ctx, t.project, string(waits)))
	case err != nil:
		_, derr := b.DB.Exec(ctx, `UPDATE ao.build_bases SET state='failed', reason=$2, ended_at=now(), removed_at=now() WHERE id=$1`, id, cut.Keep(err.Error()))
		return true, errors.Join(derr, b.removeDirs(t.project, id))
	}
	_, err = b.DB.Exec(ctx, `UPDATE ao.build_bases SET state='ready', bytes=$2, ended_at=now() WHERE id=$1`, id, launcher.DiskBytes(dir))
	return true, err
}

func (b *Builder) spec(t target, id int64, dir, work, scratch string) (launcher.FillSpec, error) {
	hosts, err := ready.EgressHosts(t.egress, "ro", nil)
	l := launcher.DefaultLimits
	l.Memory, l.CPUs, l.Pids = t.memory, t.cpus, t.pids
	if t.shm != "" {
		l.Shm = t.shm
	}
	return launcher.FillSpec{ID: id, Image: t.image, Command: t.command, Work: work, Scratch: scratch, Base: dir, Folders: t.folders, Hosts: hosts, Limits: l,
		Instance: b.Instance, Timeout: FillLimit}, err
}

// waiting ends a fill that was stopped for a reason that is not its own.
type waiting string

func (w waiting) Error() string { return string(w) }

// fill runs the fill and the probe, and stops it when a full test run begins meanwhile.
func (b *Builder) fill(ctx context.Context, t target, s launcher.FillSpec) error {
	run, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	done := make(chan struct{})
	defer close(done)
	every := b.CIEvery
	if every == 0 {
		every = time.Minute
	}
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(every):
			}
			if why, err := b.testing(run); why != "" && err == nil {
				stop(waiting(why))
				return
			}
		}
	}()
	err := b.Walls.Fill(run, s)
	if err == nil {
		err = b.Walls.Probe(run, s)
	}
	var w waiting
	if err != nil && errors.As(context.Cause(run), &w) {
		return w
	}
	return err
}

// hold says in words why no fill starts now; "" when one may.
func (b *Builder) hold(ctx context.Context, t target) (string, error) {
	stop := 90 // readiness' own default when the setting is absent (pkg/ready)
	if err := b.DB.QueryRow(ctx, `SELECT (value#>>'{}')::int FROM ao.settings WHERE key='disk_stop_pct'`).Scan(&stop); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	used, err := b.DiskUsed(b.RunDir)
	if err != nil {
		return "No fill: the disk usage cannot be read.", err
	}
	if used >= stop {
		return fmt.Sprintf("No fill: the disk is %d%% full (the limit is %d%%).", used, stop), nil
	}
	free := b.Free
	if free == nil {
		free = statfsFree
	}
	left, err := free(b.RunDir)
	if err != nil {
		return "No fill: the free disk space cannot be read.", err
	}
	need := 2 * t.readyBytes
	if need == 0 {
		need = roomFirst
	}
	if left < need {
		return fmt.Sprintf("No fill: the disk has %d MB free and a base needs %d MB.", left>>20, need>>20), nil
	}
	why, err := b.testing(ctx)
	if err != nil {
		return "No fill: whether a test run is going cannot be read (" + cut.Keep(err.Error()) + ").", nil
	}
	return why, nil
}

// testing asks every project that has CI whether a run of it is going.
func (b *Builder) testing(ctx context.Context) (string, error) {
	if b.CI == nil {
		return "", nil
	}
	slugs, err := b.CI.Projects(ctx)
	if err != nil {
		return "", err
	}
	limit := b.CIStale(ctx)
	for _, slug := range slugs {
		r, err := b.CI.Read(ctx, slug, true)
		if errors.Is(err, connector.ErrNoCIRuns) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("%s: %w", slug, err)
		}
		runs := slices.Clone(r.Base.Runs)
		for _, p := range r.PRs {
			runs = append(runs, p.CI.Runs...)
		}
		for _, x := range runs {
			since, err := time.Parse(time.RFC3339, x.Created)
			if x.State == connector.CIPending && (err != nil || time.Since(since) < limit) {
				return "The fill waits: a test run of " + slug + " is going (" + x.Workflow + ").", nil
			}
		}
	}
	return "", nil
}

func (b *Builder) note(ctx context.Context, project int64, note string) error {
	_, err := b.DB.Exec(ctx, `INSERT INTO ao.build_cache(project_id, note) VALUES ($1,$2) ON CONFLICT (project_id) DO UPDATE SET note=$2, checked_at=now()`, project, note)
	return err
}

// Clean removes the bases and layers nobody uses. A base stays while it is the newest of a project whose setting is on, or a run that has not ended chose it, or a
// container is on it. A layer goes once its base is no longer the newest and no container and no unended run holds its workspace. measure records what the layers take.
func (b *Builder) Clean(ctx context.Context, measure bool) error {
	held, err := b.sweep(ctx)
	if !measure || held.Workspaces == nil {
		return err
	}
	// measured after the lock is let go: a walk over every layer must not keep a starting run waiting
	sizes, merr := launcher.Layers(b.RunDir, nil, held, true)
	if sizes != nil {
		merr = errors.Join(merr, b.record(ctx, sizes))
	}
	return errors.Join(err, merr)
}

// sweep deletes under layerLock. It asks the database first and podman second: a run that has ended meanwhile still shows its container.
func (b *Builder) sweep(ctx context.Context) (none launcher.Holders, err error) {
	tx, err := b.DB.Begin(ctx)
	if err != nil {
		return none, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, layerLock); err != nil {
		return none, err
	}
	type row struct {
		ID, Project int64
		Newest      bool
		InUse       bool
	}
	rows, err := tx.Query(ctx, `SELECT bb.id, bb.project_id,
			bb.id = (SELECT max(n.id) FROM ao.build_bases n WHERE n.project_id=bb.project_id AND n.state='ready' AND n.removed_at IS NULL)
				AND EXISTS (SELECT 1 FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id JOIN ao.env_versions ev ON ev.id=e.current_version_id
					WHERE p.id=bb.project_id AND p.archived_at IS NULL AND cardinality(ev.cache_folders)>0),
			EXISTS (SELECT 1 FROM ao.runs r WHERE r.cache_base_id=bb.id AND r.status IN ('starting','running'))
		FROM ao.build_bases bb WHERE bb.state='ready' AND bb.removed_at IS NULL`)
	if err != nil {
		return none, err
	}
	bases, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		return none, err
	}
	rows, err = tx.Query(ctx, `SELECT c.uid::text, a.name FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id JOIN ao.agents a ON a.id=r.agent_id
		WHERE r.cache_base_id IS NOT NULL AND r.status IN ('starting','running')`)
	if err != nil {
		return none, err
	}
	starting, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ UID, Agent string }])
	if err != nil {
		return none, err
	}
	asked, cancel := context.WithTimeout(ctx, time.Minute) // starting runs wait for this lock
	defer cancel()
	held, err := b.Walls.Holders(asked)
	if err != nil {
		return none, err // nothing is deleted on a guess
	}
	for _, s := range starting {
		held.Workspaces[launcher.WorkspaceName(s.UID, s.Agent)] = true
	}
	newest := map[int64]bool{}
	var errs []error
	for _, x := range bases {
		switch {
		case x.Newest:
			newest[x.ID] = true
		case !x.InUse && !held.Bases[x.ID]:
			if err := b.removeDirs(x.Project, x.ID); err != nil {
				errs = append(errs, err) // not marked: it is tried again
			} else if _, err := tx.Exec(ctx, `UPDATE ao.build_bases SET removed_at=now() WHERE id=$1`, x.ID); err != nil {
				return none, err
			}
		}
	}
	_, err = launcher.Layers(b.RunDir, func(id int64) bool { return !newest[id] }, held, false)
	return held, errors.Join(errors.Join(errs...), err, tx.Commit(ctx))
}

func (b *Builder) record(ctx context.Context, sizes map[int64]int64) error {
	var ids, bytes []int64
	for id, n := range sizes {
		ids, bytes = append(ids, id), append(bytes, n)
	}
	_, err := b.DB.Exec(ctx, `UPDATE ao.build_cache c SET layers_bytes=coalesce((SELECT sum(s.n) FROM unnest($1::bigint[], $2::bigint[]) s(id,n) JOIN ao.build_bases bb ON bb.id=s.id WHERE bb.project_id=c.project_id), 0)`, ids, bytes)
	return err
}

// head is the commit of a detached checkout; "" for a project with no repository.
func head(work string) string {
	raw, err := os.ReadFile(filepath.Join(work, ".git", "HEAD"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func statfsFree(dir string) (int64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return 0, err
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}
