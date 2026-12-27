package basecache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

type walls struct {
	fills   []launcher.FillSpec
	fail    error
	during  func(context.Context) // while a fill runs
	held    launcher.Holders
	removed int
}

func (w *walls) Fill(ctx context.Context, s launcher.FillSpec) error {
	w.fills = append(w.fills, s)
	if w.during != nil {
		w.during(ctx)
	}
	if w.fail != nil {
		return w.fail
	}
	for i := range s.Folders {
		if err := os.WriteFile(filepath.Join(s.Base, string(rune('0'+i)), "entry"), []byte("built"), 0o600); err != nil {
			return err
		}
	}
	return ctx.Err()
}
func (w *walls) Probe(context.Context, launcher.FillSpec) error { return nil }
func (w *walls) RemoveFills(context.Context) error              { w.removed++; return nil }
func (w *walls) Holders(context.Context) (launcher.Holders, error) {
	h := launcher.Holders{Workspaces: map[string]bool{}, Bases: map[int64]bool{}}
	for k := range w.held.Bases {
		h.Bases[k] = true
	}
	return h, nil
}

type ci struct {
	state string
	err   error
}

func (c *ci) Projects(context.Context) ([]string, error) { return []string{"elsewhere"}, nil }
func (c *ci) Read(context.Context, string, bool) (*connector.CIRuns, error) {
	if c.err != nil {
		return nil, c.err
	}
	r := &connector.CIRuns{}
	r.Base.Runs = []connector.CIRun{{Workflow: "full", State: c.state, Created: time.Now().Format(time.RFC3339)}}
	return r, nil
}

type rig struct {
	t      *testing.T
	ctx    context.Context
	pool   *pgxpool.Pool
	walls  *walls
	ci     *ci
	b      *Builder
	disk   int
	commit string
}

const image = "localhost/img@sha256:1111111111111111111111111111111111111111111111111111111111111111"

func newRig(t *testing.T) *rig {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, ctx: ctx, pool: pool, walls: &walls{}, ci: &ci{err: connector.ErrNoCIRuns}, disk: 10, commit: "c1"}
	r.b = &Builder{DB: pool, Walls: r.walls, RunDir: t.TempDir(), Instance: "t", CI: r.ci, CIEvery: time.Millisecond,
		CIStale:  func(context.Context) time.Duration { return time.Hour },
		DiskUsed: func(string) (int, error) { return r.disk, nil },
		Free:     func(string) (int64, error) { return 1 << 40, nil },
		Snapshot: func(_ context.Context, _, work string) error {
			if err := os.MkdirAll(filepath.Join(work, ".git"), 0o700); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(work, ".git", "HEAD"), []byte(r.commit+"\n"), 0o600)
		}}
	r.setting("make", "/state/other/cache")
	return r
}

func (r *rig) exec(sql string, a ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, sql, a...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

// setting writes the demo project's current environment version in place.
func (r *rig) setting(command string, folders ...string) {
	if folders == nil {
		folders = []string{}
	}
	r.exec(`UPDATE ao.env_versions SET cache_folders=$1, cache_command=$2, image_ref='localhost/img', image_digest='sha256:1111111111111111111111111111111111111111111111111111111111111111'
		WHERE id=(SELECT e.current_version_id FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.slug='demo')`, folders, command)
}

func (r *rig) tick() {
	r.t.Helper()
	if err := r.b.Tick(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) clean() {
	r.t.Helper()
	if err := r.b.Clean(r.ctx, true); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) run(key string, no int) {
	r.t.Helper()
	if _, _, err := dbtest.InsertRun(r.ctx, r.pool, key, "rw", "", 900+no); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) choose(key, img string) *launcher.Base {
	r.t.Helper()
	b, err := Choose(r.ctx, r.pool, r.b.RunDir, key, img)
	if err != nil {
		r.t.Fatal(err)
	}
	return b
}

func (r *rig) status() environment.CacheState {
	r.t.Helper()
	repo := store.UnitOfWork{DB: r.pool}.Read().Environments()
	name, err := repo.OfProject(r.ctx, "demo")
	if err != nil {
		r.t.Fatal(err)
	}
	c, err := repo.Get(r.ctx, name)
	if err != nil {
		r.t.Fatal(err)
	}
	return c.Cache
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestNoSettingNoFill(t *testing.T) {
	r := newRig(t)
	r.setting("")
	r.tick()
	r.run("k", 1)
	if b := r.choose("k", image); b != nil || len(r.walls.fills) != 0 {
		t.Fatalf("base %v, %d fills without a setting", b, len(r.walls.fills))
	}
}

func TestAMissingOrFailedBaseNeverStopsARun(t *testing.T) {
	r := newRig(t)
	r.run("before", 1)
	if b := r.choose("before", image); b != nil {
		t.Fatalf("a base before any fill: %v", b)
	}
	r.tick()
	good := r.choose("before", image)
	if good == nil || good.Folders[0] != "/state/other/cache" || !exists(filepath.Join(good.Dir, "0", "entry")) {
		t.Fatalf("base %+v", good)
	}
	if s := r.status(); s.Commit != "c1" || s.Bytes == 0 || s.Failed != "" {
		t.Fatalf("status %+v", s)
	}
	r.tick()
	if len(r.walls.fills) != 1 {
		t.Fatalf("an unchanged setting filled again at once: %d", len(r.walls.fills))
	}
	if b := r.choose("before", "localhost/img@sha256:2222"); b != nil {
		t.Fatalf("a base of another image: %v", b)
	}
	r.walls.fail = errors.New("the fill command failed: boom")
	r.setting("make broken", "/state/other/cache")
	r.tick()
	r.run("after", 2)
	if b := r.choose("after", image); b == nil || b.ID != good.ID {
		t.Fatalf("after a failed fill the previous base stays: %+v", b)
	}
	if s := r.status(); s.Commit != "c1" || !strings.Contains(s.Failed, "boom") {
		t.Fatalf("status %+v", s)
	}
	r.setting("make", "/state/elsewhere")
	if b := r.choose("after", image); b != nil {
		t.Fatalf("a base of another folder list: %v", b)
	}
}

func TestABaseGoesOnceNothingUsesIt(t *testing.T) {
	r := newRig(t)
	r.tick()
	r.run("k", 1)
	old := r.choose("k", image)
	r.commit = "c2"
	r.setting("make again", "/state/other/cache")
	r.tick()
	r.clean()
	if !exists(old.Dir) {
		t.Fatal("removed while a run that has not ended chose it")
	}
	r.exec(`UPDATE ao.runs SET status='ok', ended_at=now()`)
	r.walls.held.Bases = map[int64]bool{old.ID: true}
	r.clean()
	if !exists(old.Dir) {
		t.Fatal("removed while a container is on it")
	}
	r.walls.held.Bases = nil
	r.clean()
	if exists(old.Dir) {
		t.Fatal("an old base nobody uses stays")
	}
	r.run("k2", 2)
	now := r.choose("k2", image)
	r.exec(`UPDATE ao.runs SET status='ok', ended_at=now()`)
	r.clean()
	if !exists(now.Dir) {
		t.Fatal("the newest base was removed")
	}
	r.setting("")
	r.clean()
	if exists(now.Dir) {
		t.Fatal("the setting is off and the base stays")
	}
}

func TestAFillWaits(t *testing.T) {
	r := newRig(t)
	r.disk = 95
	r.tick()
	if s := r.status(); len(r.walls.fills) != 0 || !strings.Contains(s.Note, "95% full") {
		t.Fatalf("full disk: %d fills, %+v", len(r.walls.fills), s)
	}
	r.disk, r.ci.err, r.ci.state = 10, nil, connector.CIPending
	r.tick()
	if s := r.status(); len(r.walls.fills) != 0 || !strings.Contains(s.Note, "test run of elsewhere") {
		t.Fatalf("CI going: %d fills, %+v", len(r.walls.fills), s)
	}
	r.ci.err = errors.New("the code host does not answer")
	r.tick()
	if len(r.walls.fills) != 0 {
		t.Fatal("filled though CI cannot be read")
	}
	// a test run that begins during a fill ends it, and that is not a failure
	r.ci.err = connector.ErrNoCIRuns
	r.walls.during = func(ctx context.Context) {
		r.ci.err = nil
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
	}
	r.tick()
	if s := r.status(); len(r.walls.fills) != 1 || s.Commit != "" || s.Failed != "" || !strings.Contains(s.Note, "test run") {
		t.Fatalf("stopped for CI: %d fills, %+v", len(r.walls.fills), s)
	}
	r.walls.during, r.ci.err = nil, connector.ErrNoCIRuns
	r.tick()
	if s := r.status(); s.Commit != "c1" || s.Note != "" {
		t.Fatalf("after CI: %+v", s)
	}
}

func TestARestartPublishesNothingUnfinished(t *testing.T) {
	r := newRig(t)
	r.exec(`INSERT INTO ao.build_bases(project_id, env_version, image, folders, command, state) SELECT id, 1, 'x', '{/state/x}', 'make', 'filling' FROM ao.projects WHERE slug='demo'`)
	if err := r.b.Recover(r.ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := r.pool.QueryRow(r.ctx, `SELECT count(*) FROM ao.build_bases`).Scan(&n); err != nil || n != 0 || r.walls.removed != 1 {
		t.Fatalf("%d rows left, %d removals, %v", n, r.walls.removed, err)
	}
}

type sqlKey struct{}

// after runs hook once, when Clean's query with the given text has ended.
type after struct {
	text string
	hook func()
	done bool
}

func (a *after) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, sqlKey{}, d.SQL)
}

func (a *after) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if s, _ := ctx.Value(sqlKey{}).(string); !a.done && strings.Contains(s, a.text) {
		a.done = true
		a.hook()
	}
}

// startWhileCleaning lets run k choose its base for real and lay its layer, once Clean has asked the database and before it deletes. The run gets a moment to get there, so
// a Clean that does not keep it out deletes the layer. It returns, after both have ended, the base the run got (nil: none) and whether its layer is there.
func startWhileCleaning(r *rig, before func(), dir string) (got *launcher.Base, kept bool) {
	r.t.Helper()
	layer := filepath.Join(r.b.RunDir, "ws-x-engineer", "layers", dir, "0", "upper")
	started := make(chan error, 1)
	cfg := r.pool.Config()
	a := &after{text: "SELECT c.uid::text, a.name", hook: func() {
		before()
		go func() {
			b, err := Choose(r.ctx, r.pool, r.b.RunDir, "k", image)
			if got = b; err == nil && b != nil {
				err = os.MkdirAll(layer, 0o700)
			}
			started <- err
		}()
		select {
		case err := <-started:
			started <- err
		case <-time.After(500 * time.Millisecond):
		}
	}}
	cfg.ConnConfig.Tracer = a
	pool, err := pgxpool.NewWithConfig(r.ctx, cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	defer pool.Close()
	r.b.DB = pool
	r.clean()
	r.b.DB = r.pool
	if !a.done {
		r.t.Fatal("the hook did not run")
	}
	if err := <-started; err != nil {
		r.t.Fatal(err)
	}
	return got, exists(layer)
}

func TestARunStartingOnABaseThatJustBecameReadyKeepsItsLayer(t *testing.T) {
	r := newRig(t)
	r.tick() // base 1
	r.run("k", 1)
	var id, project int64
	if err := r.pool.QueryRow(r.ctx, `INSERT INTO ao.build_bases(project_id, env_version, image, folders, command, commit_sha, state)
		SELECT project_id, env_version, image, folders, command, 'c2', 'filling' FROM ao.build_bases LIMIT 1 RETURNING id, project_id`).Scan(&id, &project); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(baseDir(r.b.RunDir, project, id), "0"), 0o700); err != nil {
		t.Fatal(err)
	}
	b, kept := startWhileCleaning(r, func() { r.exec(`UPDATE ao.build_bases SET state='ready' WHERE id=$1`, id) }, "2")
	if b == nil || b.ID != id || !kept {
		t.Fatalf("run k got %+v (layer there: %v), want base %d with its layer", b, kept, id)
	}
}

func TestARunStartingOnAnOlderBaseKeepsItsLayer(t *testing.T) {
	r := newRig(t)
	r.tick() // base 1, of the image run k has
	r.run("k", 1)
	r.exec(`INSERT INTO ao.build_bases(project_id, env_version, image, folders, command, commit_sha, state)
		SELECT project_id, env_version, 'localhost/newer', folders, command, 'c2', 'ready' FROM ao.build_bases LIMIT 1`)
	// base 1 was nobody's when Clean asked, so it may be gone and the run start without it; a run that did get it keeps its layer
	if b, kept := startWhileCleaning(r, func() {}, "1"); b != nil && !kept {
		t.Fatalf("Clean deleted the layer of base %d while run k holds that base", b.ID)
	}
}

// The broker's research questions take an advisory lock too: a cleanup at work must not hold theirs.
func TestAQuestionToTheResearcherDoesNotWaitForTheCleanup(t *testing.T) {
	r := newRig(t)
	r.tick()
	free := false
	cfg := r.pool.Config()
	cfg.ConnConfig.Tracer = &after{text: "SELECT c.uid::text, a.name", hook: func() {
		if err := r.pool.QueryRow(r.ctx, `SELECT pg_try_advisory_xact_lock(727004)`).Scan(&free); err != nil {
			t.Error(err)
		}
	}}
	pool, err := pgxpool.NewWithConfig(r.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	r.b.DB = pool
	r.clean()
	if !free {
		t.Fatal("the cleanup holds the lock of the broker's research questions (727004)")
	}
}

func TestARunDoesNotWaitOutASlowCleanup(t *testing.T) {
	r := newRig(t)
	r.tick()
	r.run("k", 1)
	tx, err := r.pool.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	if _, err := tx.Exec(r.ctx, `SELECT pg_advisory_xact_lock($1)`, layerLock); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	b, err := Choose(ctx, r.pool, r.b.RunDir, "k", image)
	if b != nil || err == nil || ctx.Err() != nil {
		t.Fatalf("Choose while the cleanup holds the lock: base %v, error %v; want its own lock timeout", b, err)
	}
}

// Deleting a project removes its rows, so nothing but the disk still says that its base is there.
func TestADeletedProjectsBaseGoes(t *testing.T) {
	r := newRig(t)
	r.tick()
	var project, base int64
	if err := r.pool.QueryRow(r.ctx, `SELECT project_id, id FROM ao.build_bases`).Scan(&project, &base); err != nil {
		t.Fatal(err)
	}
	dir := projectDir(r.b.RunDir, project)
	halfFill := filepath.Join(dir, "tmp-999", "scratch") // a restart between a fill's directories and its row
	if err := os.MkdirAll(halfFill, 0o700); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if !exists(baseDir(r.b.RunDir, project, base)) || exists(filepath.Join(dir, "tmp-999")) {
		t.Fatalf("after a tick: base there %v, half fill there %v; want true, false", exists(baseDir(r.b.RunDir, project, base)), exists(halfFill))
	}
	var by int64
	if err := r.pool.QueryRow(r.ctx, `SELECT id FROM ao.actors ORDER BY id LIMIT 1`).Scan(&by); err != nil {
		t.Fatal(err)
	}
	r.exec(`DELETE FROM ao.runs`)
	if _, err := provision.Delete(r.ctx, r.pool, noPurge{}, nil, "demo", "demo", by); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if exists(dir) {
		t.Fatalf("%s is still there after its project was deleted", dir)
	}
}

type noPurge struct{}

func (noPurge) PurgeStep(context.Context, string, string) (string, error) { return "none", nil }
