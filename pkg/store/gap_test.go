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

// A migration file merged later with a number at or below the database version must stop the migrator, naming the file (it would be skipped silently otherwise).
// The shipped set is the one baseline, so the "later merged" file is made here: 0003, beside the baseline the database already stands at.
func TestMigrateRefusesAnUnappliedFileBelowTheDatabaseVersion(t *testing.T) {
	ctx := context.Background()
	dsn := dbtest.New(t)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	baseline, err := migrations.FS.ReadFile("0747_baseline.sql")
	if err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		"0003_late.sql":     {Data: []byte("SELECT 1;")},
		"0747_baseline.sql": {Data: baseline},
	}
	if _, err := store.Migrate(ctx, dsn, files); err == nil || !strings.Contains(err.Error(), "0003_") || !errors.Is(err, store.ErrSchemaGap) {
		t.Fatalf("Migrate with a file 0003 below the top: err %v; want ErrSchemaGap naming 0003_*", err)
	}
	if err := store.CheckCompatible(ctx, pool, files); !errors.Is(err, store.ErrSchemaGap) {
		t.Errorf("CheckCompatible (ao serve) with a gap: %v; want ErrSchemaGap", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.schema_version(version) VALUES (3)`); err != nil {
		t.Fatal(err)
	}
	if applied, err := store.Migrate(ctx, dsn, files); err != nil || len(applied) != 0 {
		t.Errorf("complete database: applied %v err %v; want nothing, no error", applied, err)
	}
	if err := store.CheckCompatible(ctx, pool, files); err != nil {
		t.Errorf("CheckCompatible on a complete database: %v", err)
	}
}
