// Package diskguard keeps one run from filling the disk under Postgres and every other run (PAR-30). At the line where new runs are refused it ends the one run that wrote
// as much as is still free; when no run did, it ends none and says in the disk alert what takes the space. It deletes nothing.
package diskguard

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/runlimit"
)

const (
	Every       = 2 * time.Second  // how often the disk is looked at; at the line the runs are measured at every look
	grace       = 2 * time.Second  // what a stopped container gets before it is killed
	measureTime = 20 * time.Second // the longest a podman call, a count after a stop or the count of the parts takes
	lookWait    = time.Second      // how long a look waits for the runs' counts; a longer one goes on beside the looks and is read while it runs
	killAfter   = 2                // stops that did not take before the container is killed
	giveUpAfter = 5                // tries after which the alert says it cannot be stopped, and the guard looks at the other runs again
	keepAlert   = 10 * time.Minute // a run's alert stays at least this long, so that it reaches the phone
	partsEvery  = time.Minute      // how often the parts of a full disk are measured
)

// Disk is the filesystem of the run folder, by the formula readiness uses.
type Disk struct {
	Percent    int
	Used, Free int64
}

// Box is what the guard asks of the containers.
type Box interface {
	Inspect(ctx context.Context, name string) (contract.ContainerState, error)
	Stop(ctx context.Context, name string, grace time.Duration) error
	Kill(ctx context.Context, name string) error
	// Writable is what of a container lies outside the run's folders: the volumes its image declares (by where they are on the box) and podman's log of its output.
	Writable(ctx context.Context, name string) (volumes []Folder, logFile string, err error)
}

// Guard is one per app: every instance on the box shares the run folder.
type Guard struct {
	DB     *pgxpool.Pool
	Box    Box
	RunDir string
	Line   func(ctx context.Context) int // the percent at which new runs are refused (disk_stop_pct)
	Disk   func() (Disk, error)          // nil: statfs of RunDir
	Parts  func(context.Context) []Part  // what takes the space; nil: the run folder's own parts
	Log    *log.Logger
	counts map[int64]*tally // the count of each live run at the line
	stops  map[int64]*stop  // runs that are being ended, or ended and the others not yet counted again
	loaded bool             // the stops an earlier start of the app left are taken up
	tidy   bool             // below the line there is nothing left to close

	mu     sync.Mutex // the four below: the parts are measured beside the look
	partAt time.Time
	busy   bool
	closed int // counts the looks below the line: words measured before one are not written after it
	tells  sync.WaitGroup
}

type stop struct {
	run      liveRun
	tries    int
	stuck    bool
	recounts int // tries to count the others again that did not finish
}

// Load is one live run as Decide sees it.
type Load struct {
	ID       int64
	Written  int64 // since its own start
	Stopping bool  // it is being ended
}

// Decide names the run to end, if there is one: at the line, the one that wrote most, when that is at least what is still free. None while another is still being ended.
func Decide(free int64, atLine bool, runs []Load) (id int64, ok bool) {
	if !atLine {
		return 0, false
	}
	var most int64
	for _, r := range runs {
		if r.Stopping {
			return 0, false
		}
		if r.Written > most {
			most, id = r.Written, r.ID
		}
	}
	return id, most > 0 && most >= free
}

// Run looks at the disk until ctx ends.
func (g *Guard) Run(ctx context.Context) {
	t := time.NewTicker(Every)
	defer t.Stop()
	for {
		if err := g.Look(ctx); err != nil && ctx.Err() == nil {
			g.logf("disk guard: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (g *Guard) logf(format string, args ...any) {
	if g.Log != nil {
		g.Log.Printf(format, args...)
	}
}

func statfs(dir string) (Disk, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return Disk{}, err
	}
	if st.Blocks == 0 {
		return Disk{}, fmt.Errorf("%s reports no blocks", dir)
	}
	return Disk{Percent: int(100 * (st.Blocks - st.Bavail) / st.Blocks), Used: int64(st.Blocks-st.Bavail) * int64(st.Bsize), Free: int64(st.Bavail) * int64(st.Bsize)}, nil
}

type liveRun struct {
	id, project             int64
	kind, name, card, agent string
	// filled by measureRuns
	running  bool
	recorded bool
	counted  bool // a whole count was made; without one, written is what was seen so far
	written  int64
	folder   string // where most of what it wrote is
}

const (
	liveRuns = `r.status IN ('starting','running')`
	// a run ended for the disk after which the others were not counted again
	owedRuns = `r.limit_hit->>'disk' = 'true' AND r.limit_hit->'recounted' IS NULL AND (r.status IN ('starting','running') OR r.ended_at > now() - interval '1 day')`
)

func (g *Guard) query(ctx context.Context, where string) ([]*liveRun, error) {
	rows, err := g.DB.Query(ctx, `SELECT r.id, coalesce(c.project_id, r.project_id, 0), r.kind, r.container_name, coalesce(p.prefix||'-'||c.no, ''), coalesce(a.name, '')
		FROM ao.runs r LEFT JOIN ao.cards c ON c.id=r.card_id LEFT JOIN ao.projects p ON p.id=c.project_id LEFT JOIN ao.agents a ON a.id=r.agent_id
		WHERE `+where+` ORDER BY r.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*liveRun
	for rows.Next() {
		r := &liveRun{}
		if err := rows.Scan(&r.id, &r.project, &r.kind, &r.name, &r.card, &r.agent); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// load takes up what was begun before the app started.
func (g *Guard) load(ctx context.Context) error {
	if g.stops == nil {
		g.stops = map[int64]*stop{}
	}
	if g.loaded {
		return nil
	}
	owed, err := g.query(ctx, owedRuns)
	if err != nil {
		return err
	}
	for _, r := range owed {
		g.stops[r.id] = &stop{run: *r}
	}
	g.loaded = true
	return nil
}

// Look is one turn of the guard. A stop that was begun is finished whatever the disk reads.
func (g *Guard) Look(ctx context.Context) error {
	disk := g.Disk
	if disk == nil {
		disk = func() (Disk, error) { return statfs(g.RunDir) }
	}
	d, err := disk()
	if err != nil {
		return err
	}
	line := g.Line(ctx)
	if err := g.load(ctx); err != nil {
		return err
	}
	full := d.Percent >= line
	var runs []*liveRun
	if full || len(g.stops) > 0 {
		if runs, err = g.query(ctx, liveRuns); err != nil {
			return err
		}
	}
	held := false // no other run is chosen while one is being ended
	for _, s := range g.stops {
		held = g.settle(ctx, s, runs) || held
	}
	if !full {
		return g.below(ctx, d, line)
	}
	g.tidy = false
	if held {
		return nil
	}
	var others []*liveRun
	for _, r := range runs {
		if g.stops[r.id] == nil {
			others = append(others, r)
		}
	}
	g.measureRuns(ctx, others)
	var loads []Load
	var unguarded, counting []string
	for _, r := range others {
		if !r.running {
			continue
		}
		if !r.recorded {
			unguarded = append(unguarded, r.run())
			g.logf("disk guard: %s has no record of what its folders held at its start: it is not guarded", r.run())
			continue
		}
		if !r.counted {
			counting = append(counting, r.run())
		}
		loads = append(loads, Load{ID: r.id, Written: r.written})
	}
	if id, ok := Decide(d.Free, true, loads); ok {
		for _, r := range others {
			if r.id == id {
				return g.fill(ctx, r, runs)
			}
		}
	}
	g.tell(ctx, d, line, unguarded, counting)
	return nil
}

func up(st contract.ContainerState) bool { return st.Exists && st.Status != "exited" }

// settle takes one stop further: the container is ended, then the others are counted again from there, once. It says whether that is still going on.
func (g *Guard) settle(ctx context.Context, s *stop, runs []*liveRun) bool {
	st, err := g.Box.Inspect(ctx, s.run.name)
	if gone := err == nil && !up(st); !gone && (s.stuck || !g.end(ctx, s)) {
		return !s.stuck
	}
	g.drop() // they count from the record the recount writes anew
	if err := g.recount(ctx, s.run.id, runs); err != nil {
		g.logf("disk guard: the count after %s: %v", s.run.run(), err)
		if s.recounts++; s.recounts < giveUpAfter {
			return true
		}
	}
	if _, err := g.DB.Exec(ctx, `UPDATE ao.runs SET limit_hit = limit_hit || '{"recounted":true}'::jsonb WHERE id=$1`, s.run.id); err != nil {
		g.logf("disk guard: %s: %v", s.run.run(), err)
		return true
	}
	delete(g.stops, s.run.id)
	return false
}

// outside is what of a container lies outside the run's folders, with its size now.
func (g *Guard) outside(ctx context.Context, w *walker, name string) ([]Folder, error) {
	volumes, logFile, err := g.Box.Writable(ctx, name)
	if err != nil {
		return nil, err
	}
	for i := range volumes {
		volumes[i].Size, _ = w.tree(ctx, volumes[i].Path)
	}
	if logFile != "" {
		volumes = append(volumes, Folder{Path: logFile, Name: "the log of its output", Size: w.file(logFile)})
	}
	return volumes, ctx.Err()
}

// fill stores why the run ends, on a run that is still live, says it, and stops it: in that order, so that whoever sees the stopped container finds the reason.
func (g *Guard) fill(ctx context.Context, r *liveRun, all []*liveRun) error {
	hit := runlimit.Hit{Disk: true, DiskBytes: r.written, DiskFolder: r.folder}
	b, err := json.Marshal(hit)
	if err != nil {
		return err
	}
	tag, err := g.DB.Exec(ctx, `UPDATE ao.runs SET limit_hit = coalesce(limit_hit, '{}'::jsonb) || $2::jsonb WHERE id=$1 AND status IN ('starting','running')`, r.id, string(b))
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	s := &stop{run: *r}
	g.stops[r.id] = s
	if err := (ops.Store{DB: g.DB}).Raise(ctx, r.project, alertKey(r.id), r.alert(hit), "readiness"); err != nil {
		g.logf("disk guard: the alert of %s: %v", r.run(), err)
	}
	g.settle(ctx, s, all)
	return nil
}

func alertKey(run int64) string { return fmt.Sprintf("disk.run:%d", run) }

// run is how the run's page names it.
func (r *liveRun) run() string { return fmt.Sprintf("R-%d", r.id) }

func (r *liveRun) who() string {
	who := "The " + r.kind + " run " + r.run()
	if r.card != "" {
		who = "Run " + r.run() + " on card " + r.card
	}
	if r.agent != "" {
		who += " (" + r.agent + ")"
	}
	return who
}

func (r *liveRun) alert(h runlimit.Hit) string {
	w := r.who() + " filled the disk: it wrote " + runlimit.Bytes(h.DiskBytes)
	if h.DiskFolder != "" {
		w += ", most of it in " + h.DiskFolder
	}
	return w + ". Paranoia ended it and kept its files. New runs wait until there is space."
}

// end stops the run's container and says whether it is gone. A stop that does not take is followed by a kill, and in the end by an alert that says so.
func (g *Guard) end(ctx context.Context, s *stop) bool {
	sctx, cancel := context.WithTimeout(ctx, measureTime)
	defer cancel()
	r := &s.run
	s.tries++
	var err error
	if s.tries <= killAfter {
		err = g.Box.Stop(sctx, r.name, grace)
	} else {
		err = g.Box.Kill(sctx, r.name)
	}
	st, ierr := g.Box.Inspect(sctx, r.name)
	if ierr == nil && !up(st) {
		return true
	}
	g.logf("disk guard: %s did not stop (try %d): %v %v", r.run(), s.tries, err, ierr)
	if s.tries < giveUpAfter {
		return false
	}
	s.stuck = true
	text := r.who() + " filled the disk and cannot be stopped: podman does not end its container. The owner has to stop it on the server."
	if _, err := g.DB.Exec(sctx, `UPDATE ao.alerts SET text=$2 WHERE key=$1 AND resolved_at IS NULL`, alertKey(r.id), text); err != nil {
		g.logf("disk guard: the alert of %s: %v", r.run(), err)
	}
	return false
}

// recount starts the other runs' count again after a stop: what they wrote before it was not what filled the disk, and the disk stays over the line.
func (g *Guard) recount(ctx context.Context, ended int64, all []*liveRun) error {
	ctx, cancel := context.WithTimeout(ctx, measureTime)
	defer cancel()
	var failed error
	for _, r := range all {
		if r.id == ended || g.stops[r.id] != nil {
			continue
		}
		if err := g.countAgain(ctx, r); err != nil {
			failed = fmt.Errorf("count %s again: %w", r.run(), err)
		}
	}
	return failed
}

func (g *Guard) countAgain(ctx context.Context, r *liveRun) error {
	rec, err := read(g.RunDir, r.name)
	if err != nil {
		return nil // no record: it is not guarded, which the look says
	}
	w, err := newWalker(g.RunDir)
	if err != nil {
		return err
	}
	if rec.Folders, err = measure(ctx, w, rec.Folders); err != nil {
		return err
	}
	st, err := g.Box.Inspect(ctx, r.name)
	if err != nil {
		return err
	}
	if st.Exists {
		if rec.Outside, err = g.outside(ctx, w, r.name); err != nil {
			return err
		}
	}
	return save(g.RunDir, r.name, rec)
}
