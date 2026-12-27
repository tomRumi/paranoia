package store_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"testing/fstest"

	"agent_orchestrator/migrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// PAR-243 A2: a database that ran the first of two files with one number runs the second once, under the number the update gave it, and nothing on the next start.
func TestARenumberedFileRunsOnceOnADatabaseThatRanTheFirst(t *testing.T) {
	ctx := context.Background()
	dsn := dbtest.New(t)
	baseline, err := migrations.FS.ReadFile("0747_baseline.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, top, err := store.Known(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	// the database of dbtest stands at the shipped top, so the two cards' files take the number above it
	name := func(n int, card string) string { return fmt.Sprintf("%04d_%s.sql", n, card) }
	second := &fstest.MapFile{Data: []byte("CREATE TABLE ao.second_ran(n int);")}
	files := fstest.MapFS{"0747_baseline.sql": {Data: baseline}, name(top+1, "first"): {Data: []byte("CREATE TABLE ao.first_ran(n int);")}}
	if _, err := store.Migrate(ctx, dsn, files); err != nil {
		t.Fatal(err)
	}
	files[name(top+1, "second")] = second
	if _, err := store.Migrate(ctx, dsn, files); err == nil {
		t.Fatal("two files with one number were not refused")
	}
	delete(files, name(top+1, "second"))
	files[name(top+2, "second")] = second
	for _, want := range [][]int{{top + 2}, nil} {
		if applied, err := store.Migrate(ctx, dsn, files); err != nil || !slices.Equal(applied, want) {
			t.Fatalf("applied %v %v, want %v", applied, err, want)
		}
	}
}
