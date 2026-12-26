package configexport_test

import (
	"bytes"
	"context"
	"testing"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// PAR-221: source_project is retired. A box's row of it stops no export and is left out; an older export that holds it is taken by an import, which leaves it out too.
func TestConfigBackendLeavesARetiredSettingOut(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `INSERT INTO ao.settings(key,value) VALUES ('source_project','"demo"')`); err != nil {
		t.Fatal(err)
	}
	files, err := configexport.Export(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(files["settings.json"], []byte("source_project")) {
		t.Fatalf("the export holds it: %s", files["settings.json"])
	}
	files["settings.json"] = []byte("{\n  \"source_project\": \"demo\"\n}\n")
	dir := t.TempDir()
	if _, err := configexport.Write(dir, files); err != nil {
		t.Fatalf("an older export is refused: %v", err)
	}
	fresh, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if _, err := seed.Import(ctx, fresh, files); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := fresh.QueryRow(ctx, `SELECT count(*) FROM ao.settings WHERE key='source_project'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the import wrote it: %d %v", n, err)
	}
	if again, err := configexport.Export(ctx, fresh); err != nil || bytes.Contains(again["settings.json"], []byte("source_project")) {
		t.Fatalf("the export after the import: %v", err)
	}
}
