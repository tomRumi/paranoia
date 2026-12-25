package store_test

import (
	"context"
	"io/fs"
	"testing"
	"testing/fstest"

	"agent_orchestrator/migrations"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// Migration 0754 turns "Ask the researcher" on once, in the architect's current version of an existing install, whatever else that version holds; the owner's later "off" stays off over a
// restart (the migration does not run again, and the seed leaves an existing agent alone).
func TestMigration0754GivesAnEditedArchitectTheResearchSwitchOnce(t *testing.T) {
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
	all, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range all {
		if n < "0754" {
			b, err := migrations.FS.ReadFile(n)
			if err != nil {
				t.Fatal(err)
			}
			before[n] = &fstest.MapFile{Data: b}
		}
	}
	apply := func() {
		if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
			t.Fatal(err)
		}
	}
	right := func() (s string) {
		pool.QueryRow(ctx, `SELECT coalesce(v.permissions->'actions'->>'research','unset')||' '||coalesce(v.permissions->'fields'->>'description','') FROM ao.agents a JOIN ao.agent_versions v ON v.id=a.current_version_id WHERE a.name='architect'`).Scan(&s)
		return
	}
	x(`DROP SCHEMA ao CASCADE`)
	if _, err := store.Migrate(ctx, dsn, before); err != nil {
		t.Fatal(err)
	}
	// today's seed writes the columns of 0757; they go again before the migrations run
	x(`ALTER TABLE ao.env_versions ADD COLUMN cache_folders text[] NOT NULL DEFAULT '{}', ADD COLUMN cache_command text NOT NULL DEFAULT ''`)
	apply()
	x(`ALTER TABLE ao.env_versions DROP COLUMN cache_folders, DROP COLUMN cache_command`)
	if got := right(); got != "true rw" {
		t.Errorf("a fresh install: %q", got)
	}
	x(`UPDATE ao.agent_versions SET permissions=jsonb_set(permissions #- '{actions}', '{fields,description}', '"ro"')`) // an install from before, its architect edited by the owner
	if _, err := store.Migrate(ctx, dsn, migrations.FS); err != nil {
		t.Fatal(err)
	}
	if got := right(); got != "true ro" {
		t.Errorf("after the update: %q", got)
	}
	x(`UPDATE ao.agent_versions SET permissions=jsonb_set(permissions,'{actions,research}','false')`)
	if _, err := store.Migrate(ctx, dsn, migrations.FS); err != nil {
		t.Fatal(err)
	}
	apply()
	if got := right(); got != "false ro" {
		t.Errorf("the owner's off after a restart: %q", got)
	}
}
