package seed

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// What a person removed stays removed: the seed does not write an object whose name has a tombstone (migration 0739), however often it runs, and a name used again by a person is
// the person's. Every kind of object the seed writes: credentials, skill sources, providers, code hosts and tool servers.
func TestTheSeedDoesNotWriteWhatWasRemoved(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	files := map[string][]byte{
		"secret-refs.json":             []byte(`[{"name":"tok","path":"agent_orchestrator/credentials/tok","field":"value","kind":"tool"}]`),
		"skill-sources.json":           []byte(`[{"name":"team","url":"https://x.test/t.git","ref":"main"}]`),
		"providers/prov/provider.json": []byte(`{"wire":"openai","base_url":"https://x.test/v1","auth":"none","note":"","enabled":true,"module_config":{},"egress_hosts":[]}`),
		"providers/prov/models.json":   []byte(`[{"model":"m1","enabled":true}]`),
		"code-hosts/gitea.json":        []byte(`{"module":"forgejo","web_url":"http://x.test","api_url":"http://x.test","bundled":false,"host_config":{"url_key":"u","repo_key":"r","token_env":"t"}}`),
		"mcp/site.json":                []byte(`{"transport":"http","url":"http://127.0.0.1:9/mcp","ro_strategy":"gateway_allowlist","auth_scheme":"bearer"}`),
	}
	for _, k := range []struct{ table, name string }{{"secret_refs", "tok"}, {"skill_sources", "team"}, {"providers", "prov"}, {"code_hosts", "gitea"}, {"mcp_servers", "site"}} {
		count := func(where string) (n int) {
			pool.QueryRow(ctx, `SELECT count(*) FROM ao.`+k.table+` WHERE name=$1 AND `+where, k.name).Scan(&n)
			return
		}
		if _, err := ImportOnto(ctx, pool, files); err != nil {
			t.Fatalf("%s: %v", k.table, err)
		}
		if count("removed_at IS NULL") != 1 {
			t.Fatalf("%s: the import did not add it", k.table)
		}
		if _, err := pool.Exec(ctx, `UPDATE ao.`+k.table+` SET removed_at=now() WHERE name=$1`, k.name); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 3; i++ { // again and again: nothing comes back, nothing fails
			if _, err := ImportOnto(ctx, pool, files); err != nil {
				t.Fatalf("%s: import %d after the remove: %v", k.table, i+1, err)
			}
		}
		if count("removed_at IS NULL") != 0 || count("removed_at IS NOT NULL") != 1 {
			t.Fatalf("%s: the seed wrote a removed object again: live %d removed %d", k.table, count("removed_at IS NULL"), count("removed_at IS NOT NULL"))
		}
	}
	// a person's object of a removed name is the person's: the seed leaves it alone
	if _, err := pool.Exec(ctx, `INSERT INTO ao.skill_sources(name,kind,url,ref) VALUES ('team','git','https://own.test/t.git','main')`); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportOnto(ctx, pool, files); err != nil {
		t.Fatal(err)
	}
	var url string
	if err := pool.QueryRow(ctx, `SELECT url FROM ao.skill_sources WHERE name='team' AND removed_at IS NULL`).Scan(&url); err != nil || url != "https://own.test/t.git" {
		t.Fatalf("a person's source of the same name: %q %v", url, err)
	}
}

// A project's mcp.json names the credentials of its servers; one a person removed is not made again (the first seed made the row, a later seed found it removed and then failed), and
// the server that needs it is not written without it.
func TestAProjectServerOfARemovedCredentialIsNotWritten(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	root := t.TempDir()
	dir := filepath.Join(root, "projects", "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mcp := `{"servers":[{"name":"notes","url":"http://127.0.0.1:9/mcp","credential":{"name":"projects/demo/notes/token","path":"projects/demo/notes","field":"token"}}]}`
	if err := os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(mcp), 0o644); err != nil {
		t.Fatal(err)
	}
	dbtest.NewProject(t, ctx, pool, "demo")
	run := func() {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := applyProjectServers(ctx, tx, root); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	n := func(table, where string) (c int) {
		pool.QueryRow(ctx, `SELECT count(*) FROM ao.`+table+` WHERE `+where).Scan(&c)
		return
	}
	run()
	if n("secret_refs", "name='projects/demo/notes/token' AND removed_at IS NULL") != 1 || n("mcp_servers", "name='notes' AND removed_at IS NULL") != 1 {
		t.Fatal("the first seed did not make the credential and the server")
	}
	pool.Exec(ctx, `UPDATE ao.mcp_servers SET removed_at=now() WHERE name='notes'`)
	pool.Exec(ctx, `UPDATE ao.secret_refs SET removed_at=now() WHERE name='projects/demo/notes/token'`)
	run()
	run()
	if n("secret_refs", "name='projects/demo/notes/token' AND removed_at IS NULL") != 0 || n("mcp_servers", "name='notes' AND removed_at IS NULL") != 0 {
		t.Fatal("a removed credential or server came back")
	}
}
