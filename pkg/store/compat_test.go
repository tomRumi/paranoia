package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"agent_orchestrator/migrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// withExtra is the next release's migrations: this binary's files plus the given ones.
func withExtra(t *testing.T, extra map[string]string) fstest.MapFS {
	t.Helper()
	fsys := fstest.MapFS{}
	ents, _ := migrations.FS.ReadDir(".")
	for _, e := range ents {
		b, _ := migrations.FS.ReadFile(e.Name())
		fsys[e.Name()] = &fstest.MapFile{Data: b}
	}
	for n, body := range extra {
		fsys[n] = &fstest.MapFile{Data: []byte(body)}
	}
	return fsys
}

// LLD 5.2: a binary runs on a database that is newer only by additive migrations (the rollback of a release swaps the binaries back and keeps the data), and refuses one that is newer
// by a breaking migration (only the pre-deploy backup goes back from that). The runner records each file's "-- compat: " line.
func TestTheBinaryRunsOnADatabaseAheadOnlyByAdditiveMigrations(t *testing.T) {
	ctx := context.Background()
	dsn := dbtest.New(t)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	compat := func(v int) (c string) {
		if err := pool.QueryRow(ctx, `SELECT compat FROM ao.schema_version WHERE version=$1`, v).Scan(&c); err != nil {
			t.Fatalf("compat of %d: %v", v, err)
		}
		return c
	}
	if c := compat(747); c != "breaking" { // the baseline (0747, its header says breaking): no binary from before it reads its schema
		t.Errorf("the baseline 0747 is %q; want breaking", c)
	}
	next := withExtra(t, map[string]string{"9001_probe.sql": "-- compat: additive\n-- 9001: a new table\nCREATE TABLE ao.compat_probe (id int);\n"})
	if applied, err := store.Migrate(ctx, dsn, next); err != nil || len(applied) != 1 || compat(9001) != "additive" {
		t.Fatalf("the next release's migrate: applied %v err %v", applied, err)
	}
	if err := store.CheckCompatible(ctx, pool, migrations.FS); err != nil {
		t.Errorf("this binary (ao serve) on a database ahead by one additive migration: %v; want it to run", err)
	}
	if applied, err := store.Migrate(ctx, dsn, migrations.FS); err != nil || len(applied) != 0 {
		t.Errorf("this binary's ao migrate on that database: applied %v err %v; want nothing, no error", applied, err)
	}
	after := withExtra(t, map[string]string{"9001_probe.sql": "-- compat: additive\nCREATE TABLE ao.compat_probe (id int);\n",
		"9002_drop.sql": "-- compat: breaking\n-- 9002: the table goes\nDROP TABLE ao.compat_probe;\n"})
	if _, err := store.Migrate(ctx, dsn, after); err != nil || compat(9002) != "breaking" {
		t.Fatalf("a breaking migration: %v", err)
	}
	if err := store.CheckCompatible(ctx, pool, migrations.FS); !errors.Is(err, store.ErrSchemaNewer) || !strings.Contains(err.Error(), "9002") {
		t.Errorf("this binary on a database ahead by a breaking migration: %v; want ErrSchemaNewer naming 9002", err)
	}
	if _, err := store.Migrate(ctx, dsn, migrations.FS); !errors.Is(err, store.ErrSchemaNewer) {
		t.Errorf("this binary's ao migrate on it: %v; want ErrSchemaNewer", err)
	}
}
