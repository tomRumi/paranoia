package ops

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// seededDB is a seeded database (project demo) and demo's id.
func seededDB(t *testing.T) (*pgxpool.Pool, int64) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var demo int64
	if err := pool.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug='demo'`).Scan(&demo); err != nil {
		t.Fatal(err)
	}
	return pool, demo
}

// An alert names its project, and none is opened for a project that is archived or gone: nothing would ever close it.
func TestRaiseForAProject(t *testing.T) {
	db, demo := seededDB(t)
	s, ctx := Store{DB: db}, context.Background()
	must(t, s.Raise(ctx, demo, "deputy-check:DEMO-1", "failed", "deputy_check"))
	must(t, s.Raise(ctx, 0, "engine.loop", "stopped", "engine"))
	must(t, s.Raise(ctx, 1<<40, "deputy-check:GONE-1", "failed", "deputy_check"))
	if got := q(t, db, `SELECT string_agg(key||'='||coalesce(project_id::text,'box'), ' ' ORDER BY id) FROM ao.alerts`); got != "deputy-check:DEMO-1="+q(t, db, `SELECT $1::bigint`, demo)+" engine.loop=box" {
		t.Errorf("alerts %q", got)
	}
	if _, err := db.Exec(ctx, `UPDATE ao.projects SET archived_at=now() WHERE id=$1`, demo); err != nil {
		t.Fatal(err)
	}
	must(t, s.Raise(ctx, demo, "deputy-check:DEMO-2", "failed", "deputy_check"))
	if n := q(t, db, `SELECT count(*) FROM ao.alerts WHERE key='deputy-check:DEMO-2'`); n != "0" {
		t.Errorf("an archived project got %s alert(s)", n)
	}
	if n := q(t, db, `SELECT count(*) FROM ao.history WHERE action='alert.raised' AND summary LIKE '%DEMO-2%'`); n != "0" {
		t.Errorf("history says an alert was raised for an archived project")
	}
}

// A raise that comes while the project is being archived waits for the archive and then opens nothing; without the row lock it would read the project as active and leave
// an open alert behind the close.
func TestRaiseWaitsForAnArchiveUnderWay(t *testing.T) {
	db, demo := seededDB(t)
	s, ctx := Store{DB: db}, context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM ao.projects WHERE id=$1 FOR UPDATE`, demo); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.projects SET archived_at=now() WHERE id=$1`, demo); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Raise(ctx, demo, "deputy-check:DEMO-1", "failed", "deputy_check") }()
	for waited := false; !waited; {
		select {
		case err := <-done:
			t.Fatalf("the raise did not wait for the archive (err %v)", err)
		case <-time.After(20 * time.Millisecond):
			waited = q(t, db, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`) != "0"
		}
	}
	must(t, tx.Commit(ctx))
	must(t, <-done)
	if n := q(t, db, `SELECT count(*) FROM ao.alerts WHERE resolved_at IS NULL`); n != "0" {
		t.Errorf("%s alert(s) left open for the archived project", n)
	}
}
