package configexport_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PAR-30: the /state size is retired. An export holds it no longer, and an older export that does is still taken by an import.
func TestAnOlderExportWithTheStateSizeImports(t *testing.T) {
	ctx := context.Background()
	open := func() *pgxpool.Pool {
		pool, err := store.Open(ctx, dbtest.New(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	from := open()
	if _, err := seed.Import(ctx, from, map[string][]byte{"envs/shop.json": []byte(`{"description":"d","kind":"retired","project":null,"version":{"image_ref":"localhost/x","image_digest":null,"tools":[],"egress":[],"memory":"2g","cpus":2,"pids":256,"shm":null,"state_max_mb":512,"browser":false,"allow_dangerous":false,"skills":[],"cache_folders":[],"cache_command":"","slots":{},"mcp_servers":[],"secrets":[]}}`)}); err != nil {
		t.Fatalf("an older export is refused: %v", err)
	}
	files, err := configexport.Export(ctx, from)
	if err != nil {
		t.Fatal(err)
	}
	env := files["envs/shop.json"]
	if !bytes.Contains(env, []byte(`"pids": 256`)) || bytes.Contains(env, []byte("state_max")) {
		t.Fatalf("the export after the import: %s", strings.TrimSpace(string(env)))
	}
}
