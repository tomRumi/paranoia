package provision_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/provision"
)

// alertRig opens a card alert and a project alert of demo, one alert of another project and one about the box, and returns demo's id.
func alertRig(t *testing.T) (context.Context, *pgxpool.Pool, int64, int64) {
	t.Helper()
	ctx, pool, by := seeded(t)
	var demo, other int64
	if err := pool.QueryRow(ctx, `SELECT (SELECT id FROM ao.projects WHERE slug='demo'), (SELECT id FROM ao.projects WHERE slug<>'demo' AND kind<>'system' ORDER BY id LIMIT 1)`).Scan(&demo, &other); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.alerts(key, episode, cause, text, project_id) VALUES
		('deputy-check:DEMO-1', 1, 'deputy_check', 'x', $1), ('deputy-check-slot:demo', 1, 'deputy_check_slot', 'x', $1),
		('deputy-check:OTHER-1', 1, 'deputy_check', 'x', $2), ('engine.loop', 1, 'engine', 'x', NULL)`, demo, other); err != nil {
		t.Fatal(err)
	}
	return ctx, pool, by, demo
}

// closedRight: demo's two alerts are closed, the other project's and the box's stay open, and history has one line with the number.
func closedRight(t *testing.T, ctx context.Context, pool *pgxpool.Pool, demo int64) {
	t.Helper()
	var open, lines string
	if err := pool.QueryRow(ctx, `SELECT coalesce(string_agg(key, ',' ORDER BY key), '') FROM ao.alerts WHERE resolved_at IS NULL`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != "deputy-check:OTHER-1,engine.loop" {
		t.Errorf("open alerts %q; want the other project's and the box's alone", open)
	}
	if err := pool.QueryRow(ctx, `SELECT coalesce(string_agg(summary, ' | '), '') FROM ao.history WHERE action='alert.resolved' AND project_id=$1`, demo).Scan(&lines); err != nil {
		t.Fatal(err)
	}
	if lines != "closed 2 open alert(s) of project demo" {
		t.Errorf("history %q; want one line with the number closed", lines)
	}
}

func TestArchiveClosesTheProjectsAlerts(t *testing.T) {
	ctx, pool, by, demo := alertRig(t)
	if err := provision.Archive(ctx, pool, "demo", by); err != nil {
		t.Fatal(err)
	}
	closedRight(t, ctx, pool, demo)
}

// A delete closes them in its archive step, so one that stops part way has closed them too, and the finished one has still one line.
func TestDeleteClosesTheProjectsAlerts(t *testing.T) {
	ctx, pool, by, demo := alertRig(t)
	p := &purger{failAt: "memory"}
	if _, err := provision.Delete(ctx, pool, p, nil, "demo", "demo", by); err == nil {
		t.Fatal("the failing purge step did not stop the delete")
	}
	closedRight(t, ctx, pool, demo)
	p.failAt = ""
	if _, err := provision.Delete(ctx, pool, p, nil, "demo", "demo", by); err != nil {
		t.Fatal(err)
	}
	closedRight(t, ctx, pool, demo)
}

// An alert still open when the last step of a delete runs (archived by a version that closed nothing) is closed there.
func TestDeleteOfAnArchivedProjectClosesItsAlerts(t *testing.T) {
	ctx, pool, by, demo := alertRig(t)
	if _, err := pool.Exec(ctx, `UPDATE ao.projects SET archived_at=now() WHERE id=$1`, demo); err != nil {
		t.Fatal(err)
	}
	if _, err := provision.Delete(ctx, pool, &purger{}, nil, "demo", "demo", by); err != nil {
		t.Fatal(err)
	}
	closedRight(t, ctx, pool, demo)
}
