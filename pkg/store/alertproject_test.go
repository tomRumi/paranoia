package store_test

import (
	"context"
	"testing"
	"testing/fstest"

	"agent_orchestrator/migrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// Migration 0749 links the alerts left open by an earlier version to their project, and closes those whose project is archived or gone, once, with one history line.
func TestMigration0749ClosesTheAlertsOfProjectsThatAreGone(t *testing.T) {
	ctx := context.Background()
	dsn := dbtest.New(t)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	before := fstest.MapFS{}
	for _, n := range []string{"0747_baseline.sql", "0748_skill_source_all_skills.sql"} {
		b, err := migrations.FS.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		before[n] = &fstest.MapFile{Data: b}
	}
	x(`DROP SCHEMA ao CASCADE`)
	if _, err := store.Migrate(ctx, dsn, before); err != nil {
		t.Fatal(err)
	}
	x(`INSERT INTO ao.actors(kind,name) VALUES ('system','system')`)
	x(`INSERT INTO ao.workflows(slug,name,kind) VALUES ('w','w','template')`)
	// dbtest.Project copies the template env as today's code does, with the columns of 0757; they go again before the migrations run
	x(`ALTER TABLE ao.env_versions ADD COLUMN cache_folders text[] NOT NULL DEFAULT '{}', ADD COLUMN cache_command text NOT NULL DEFAULT ''`)
	for _, slug := range []string{"live", "old"} {
		dbtest.Project(t, ctx, pool, "w", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id,created_at) VALUES ($1,upper($1),'x',(SELECT id FROM ao.workflows WHERE slug='w'),now()-interval '30 days') RETURNING id`, slug)
	}
	x(`ALTER TABLE ao.env_versions DROP COLUMN cache_folders, DROP COLUMN cache_command`)
	x(`UPDATE ao.projects SET archived_at=now() WHERE slug='old'`)
	// LIVE-2 is a card made after the alert of an earlier LIVE-2 opened
	x(`INSERT INTO ao.cards(project_id,no,title,stage_key,created_by,created_at) SELECT p.id,c.no,'c','build',(SELECT id FROM ao.actors WHERE name='system'),now()-c.age::interval
		FROM ao.projects p, (VALUES ('live',1,'20 days'),('live',2,'1 day'),('old',1,'20 days')) c(slug,no,age) WHERE p.slug=c.slug`)
	x(`INSERT INTO ao.alerts(key,episode,cause,text,opened_at) SELECT k,1,'c','t',now()-interval '10 days' FROM unnest(ARRAY['deputy-check:LIVE-1','deputy-check:LIVE-2','deputy-check:OLD-1',
		'deputy-check:DEMO-7','deputy-check-slot:live','deputy-check-slot:gone','ci.red']) k`)
	if _, err := store.Migrate(ctx, dsn, migrations.FS); err != nil {
		t.Fatal(err)
	}
	var open, lines string
	if err := pool.QueryRow(ctx, `SELECT string_agg(a.key||'='||coalesce(p.slug,'box'), ' ' ORDER BY a.id) FROM ao.alerts a LEFT JOIN ao.projects p ON p.id=a.project_id WHERE a.resolved_at IS NULL`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if want := "deputy-check:LIVE-1=live deputy-check-slot:live=live ci.red=box"; open != want {
		t.Errorf("open %q; want %q", open, want)
	}
	if err := pool.QueryRow(ctx, `SELECT coalesce(string_agg(summary, ' | '), '') FROM ao.history WHERE action='alert.resolved'`).Scan(&lines); err != nil {
		t.Fatal(err)
	}
	if want := "closed 4 open alert(s) left behind by projects that are archived or gone"; lines != want {
		t.Errorf("history %q; want %q", lines, want)
	}
}
