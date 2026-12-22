package main

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"agent_orchestrator/pkg/mcpreg"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// `ao mcp add` fills the same registration the form fills: nothing the form cannot say, and nothing the flags drop.
func TestMcpAddFlagsBecomeTheRegistration(t *testing.T) {
	s, err := parseMcpAdd([]string{"--name", "memo", "--url", "http://127.0.0.1:8321/mcp", "--tools", "recall, learn,", "--cred-path", "m/ao-p-{project}", "--cred-field", "run.{agent}", "--class", "read", "--all-runs", "--keeps", "--note", "n"})
	if err != nil {
		t.Fatal(err)
	}
	want := mcpreg.Server{Name: "memo", URL: "http://127.0.0.1:8321/mcp", Tools: []string{"recall", "learn"}, CredPath: "m/ao-p-{project}", CredField: "run.{agent}", ToolClass: "read", AllRuns: true, Keeps: true, Note: "n"}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("got %+v", s)
	}
	if err := s.Check(); err != nil {
		t.Errorf("the registration the flags make is refused by the one check: %v", err)
	}
	if _, err := parseMcpAdd([]string{"--name", "x", "stray"}); err == nil || !strings.Contains(err.Error(), "stray") {
		t.Errorf("a stray argument was accepted: %v", err)
	}
	if _, err := parseMcpAdd([]string{"--nonsense"}); err == nil {
		t.Error("an unknown flag was accepted")
	}
}

// R2-3 by the command: `ao mcp add --secret` on a server a project already slots is held to the same rule as the form (broker.SaveMCPServer), and a refusal leaves the row as it was.
func TestMcpAddOfASlottedServerIsHeldToTheProjectsSecretRule(t *testing.T) {
	ctx := context.Background()
	dsn := dbtest.New(t)
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`WITH a AS (INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id) INSERT INTO ao.users(id,login,display_name,role,password_hash) SELECT id,'boss','boss','owner','x' FROM a`,
		`INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('other-pw','projects/other/site-mcp','password'), ('demo-pw','projects/demo/site-mcp','password')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AO_DSN", dsn)
	add := func(secret string) int {
		return mcpCmd(ctx, []string{"add", "--name", "site", "--url", "http://127.0.0.1:8321/mcp", "--secret", secret})
	}
	if rc := add("demo-pw"); rc != 0 {
		t.Fatalf("control: a new server with the project's own secret: rc %d", rc)
	}
	dbtest.Slots(t, ctx, pool, "demo", `slots || jsonb_build_object('target', (SELECT id FROM ao.mcp_servers WHERE name='site'))`)
	if rc := add("other-pw"); rc == 0 {
		t.Fatal("a slotted server was saved with another project's secret by the command")
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.mcp_servers m JOIN ao.secret_refs r ON r.id=m.rw_secret_ref_id WHERE m.name='site' AND r.name='demo-pw'`).Scan(&n)
	if n != 1 {
		t.Fatal("the refused save changed the row")
	}
}
