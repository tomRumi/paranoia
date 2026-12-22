package mcpreg_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/mcpreg"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// A registration the gateway could not use is refused in words before anything is written. No database.
func TestCheckRefusesWhatTheGatewayCannotUse(t *testing.T) {
	good := mcpreg.Server{Name: "notes", URL: "http://127.0.0.1:8321/mcp"}
	if err := good.Check(); err != nil {
		t.Fatalf("a plain server was refused: %v", err)
	}
	for _, c := range []struct {
		why  string
		edit func(*mcpreg.Server)
		say  string
	}{
		{"a name with a space", func(s *mcpreg.Server) { s.Name = "my notes" }, "lower case"},
		{"the factory's own name", func(s *mcpreg.Server) { s.Name = "factory" }, "taken"},
		{"a file address", func(s *mcpreg.Server) { s.URL = "file:///etc/passwd" }, "http://"},
		{"no host", func(s *mcpreg.Server) { s.URL = "http://" }, "http://"},
		{"half a template", func(s *mcpreg.Server) { s.CredPath = "m/p-{project}" }, "both"},
		{"a template and a secret", func(s *mcpreg.Server) { s.CredPath, s.CredField, s.Secret = "m/p", "f", "x" }, "one credential"},
		{"a placeholder nobody fills", func(s *mcpreg.Server) { s.CredPath, s.CredField = "m/p-{card}", "f" }, "{card}"},
		{"a path with no mount", func(s *mcpreg.Server) { s.CredPath, s.CredField = "p", "f" }, "<mount>/<path>"},
		{"a tool list with a space in a name", func(s *mcpreg.Server) { s.Tools = []string{"recall learn"} }, "tool name"},
		{"a class that does not exist", func(s *mcpreg.Server) { s.ToolClass = "safe" }, "tool class"},
	} {
		s := good
		c.edit(&s)
		err := s.Check()
		if _, ok := err.(contract.Refusal); !ok || !strings.Contains(err.Error(), c.say) {
			t.Errorf("%s: got %v, want a refusal saying %q", c.why, err, c.say)
		}
	}
	tpl := good
	tpl.CredPath, tpl.CredField = "agent_orchestrator/memory/ao-p-{project}", "run.{agent}"
	if err := tpl.Check(); err != nil {
		t.Errorf("a templated credential was refused: %v", err)
	}
}

func rig(t *testing.T) (context.Context, *pgxpool.Pool, int64, int64) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var sys, owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system' LIMIT 1`).Scan(&sys)
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id`).Scan(&owner)
	return ctx, pool, sys, owner
}

// The seed replaces a row it wrote, never a row a person saved (the rule of the common rules and the agents' role text). Needs the database: NOT SEEN on the Mac.
func TestTheSeedNeverOverwritesWhatTheOwnerSaved(t *testing.T) {
	ctx, pool, sys, owner := rig(t)
	s := mcpreg.Server{Name: "memo", URL: "http://127.0.0.1:1/mcp", Tools: []string{"recall"}, AllRuns: true, Note: "seed text"}
	if ok, err := mcpreg.Seed(ctx, pool, sys, s); err != nil || !ok {
		t.Fatalf("first seed: %v %v", ok, err)
	}
	s.Note = "seed text 2"
	if ok, err := mcpreg.Seed(ctx, pool, sys, s); err != nil || !ok {
		t.Fatalf("a seed row nobody touched must be replaced: %v %v", ok, err)
	}
	s.Note, s.Tools = "the owner's words", nil
	if err := mcpreg.Save(ctx, pool, owner, s); err != nil {
		t.Fatal(err)
	}
	s.Note, s.Tools = "seed text 3", []string{"recall"}
	if ok, err := mcpreg.Seed(ctx, pool, sys, s); err != nil || ok {
		t.Fatalf("the seed overwrote a saved row: wrote=%v err=%v", ok, err)
	}
	rows, _ := mcpreg.List(ctx, pool)
	for _, r := range rows {
		if r.Name == "memo" && (r.Note != "the owner's words" || len(r.Tools) != 0 || r.By != "boss") {
			t.Errorf("the owner's row changed: %+v", r)
		}
	}
}

// A removal that would leave an environment or a slot pointing at nothing is refused; an unused one goes, with its tool classes.
func TestRemoveRefusesAServerInUse(t *testing.T) {
	ctx, pool, _, owner := rig(t)
	if err := mcpreg.Save(ctx, pool, owner, mcpreg.Server{Name: "gone", URL: "http://127.0.0.1:1/mcp", Tools: []string{"a"}, ToolClass: "read"}); err != nil {
		t.Fatal(err)
	}
	dbtest.Slots(t, ctx, pool, "demo", `slots || jsonb_build_object('target', (SELECT id FROM ao.mcp_servers WHERE name='gone'))`)
	if err := mcpreg.Remove(ctx, pool, owner, "gone"); err == nil || !strings.Contains(err.Error(), "demo") {
		t.Fatalf("a server a slot names was removed: %v", err)
	}
	dbtest.Slots(t, ctx, pool, "demo", `slots - 'target'`)
	if err := mcpreg.Remove(ctx, pool, owner, "gone"); err != nil {
		t.Fatal(err)
	}
}

func classes(ctx context.Context, pool *pgxpool.Pool, server string) map[string]string {
	out := map[string]string{}
	rows, _ := pool.Query(ctx, `SELECT t.name, t.class FROM ao.mcp_tools t JOIN ao.mcp_servers m ON m.id=t.server_id WHERE m.name=$1`, server)
	defer rows.Close()
	for rows.Next() {
		var n, c string
		rows.Scan(&n, &c)
		out[n] = c
	}
	return out
}

// Editing a server in the form or with `ao mcp add` says only what those carry: the strategy, the tools the ready check requires and the read-only secret stay as the row has them (editing the
// note of project_memory must not stop the ready check requiring recall). Needs the database: NOT SEEN on the Mac.
func TestASaveKeepsWhatTheFormDoesNotCarry(t *testing.T) {
	ctx, pool, sys, owner := rig(t)
	s := mcpreg.Server{Name: "memo", URL: "http://127.0.0.1:1/mcp", Tools: []string{"recall"}, ToolClass: "read", Keeps: true, Note: "seed", ROStrategy: "no_writes", RequireTools: []string{"recall"}}
	if ok, err := mcpreg.Seed(ctx, pool, sys, s); err != nil || !ok {
		t.Fatalf("seed: %v %v", ok, err)
	}
	pool.Exec(ctx, `UPDATE ao.mcp_servers SET ro_secret_ref_id=(SELECT id FROM ao.secret_refs LIMIT 1) WHERE name='memo'`)
	var ro0 *int64
	pool.QueryRow(ctx, `SELECT ro_secret_ref_id FROM ao.mcp_servers WHERE name='memo'`).Scan(&ro0)
	form := mcpreg.Server{Name: "memo", URL: "http://127.0.0.1:1/mcp", Tools: []string{"recall"}, ToolClass: "read", Keeps: true, Note: "the owner's words"} // what the form sends
	if err := mcpreg.Save(ctx, pool, owner, form); err != nil {
		t.Fatal(err)
	}
	var strat, note string
	var req []string
	var ro1 *int64
	pool.QueryRow(ctx, `SELECT ro_strategy, require_tools, note, ro_secret_ref_id FROM ao.mcp_servers WHERE name='memo'`).Scan(&strat, &req, &note, &ro1)
	if note != "the owner's words" || strat != "no_writes" || len(req) != 1 || req[0] != "recall" || ro0 == nil || ro1 == nil || *ro0 != *ro1 {
		t.Errorf("a GUI save dropped what it does not carry: note=%q strategy=%q require=%v ro_secret %v -> %v", note, strat, req, ro0, ro1)
	}
	form.CredPath, form.CredField = "m/ao-p-{project}", "run.{agent}" // a template excludes a read-only secret (0101 check): saving one clears it instead of failing
	if err := mcpreg.Save(ctx, pool, owner, form); err != nil {
		t.Errorf("saving a template over a row with a read-only secret: %v", err)
	}
	if err := mcpreg.Save(ctx, pool, owner, mcpreg.Server{Name: "fresh", URL: "http://127.0.0.1:2/mcp"}); err != nil {
		t.Fatal(err)
	}
	pool.QueryRow(ctx, `SELECT ro_strategy, require_tools FROM ao.mcp_servers WHERE name='fresh'`).Scan(&strat, &req)
	if strat != "gateway_allowlist" || len(req) != 0 {
		t.Errorf("a new row starts with the defaults: %q %v", strat, req)
	}
}

// ToolClass (the seed and `ao mcp add`) classes the listed tools: a tool taken off the list loses the read class it was given. Needs the database: NOT SEEN.
func TestASaveThatClassesTheListedToolsTakesTheReadClassAwayFromAToolTakenOffTheList(t *testing.T) {
	ctx, pool, _, owner := rig(t)
	s := mcpreg.Server{Name: "notes", URL: "http://127.0.0.1:1/mcp", Tools: []string{"a", "b"}, ToolClass: "read"}
	if err := mcpreg.Save(ctx, pool, owner, s); err != nil {
		t.Fatal(err)
	}
	if c := classes(ctx, pool, "notes"); c["a"] != "read" || c["b"] != "read" {
		t.Fatalf("both listed tools are read: %v", c)
	}
	s.Tools = []string{"a"} // b taken off the list
	if err := mcpreg.Save(ctx, pool, owner, s); err != nil {
		t.Fatal(err)
	}
	if c := classes(ctx, pool, "notes"); c["a"] != "read" || c["b"] != "" {
		t.Errorf("a tool removed from the list kept its read class: %v", c)
	}
	// a dangerous class that someone else set is not the list's to lower: a save that names no ToolClass (the form's) touches no class, the read class of "a" included
	pool.Exec(ctx, `INSERT INTO ao.mcp_tools(server_id,name,class) SELECT id,'c','dangerous' FROM ao.mcp_servers WHERE name='notes'`)
	s.Tools, s.ToolClass = []string{"a", "c"}, ""
	if err := mcpreg.Save(ctx, pool, owner, s); err != nil {
		t.Fatal(err)
	}
	if c := classes(ctx, pool, "notes"); c["c"] != "dangerous" {
		t.Errorf("a dangerous tool was lowered by a save that did not class it: %v", c)
	}
	if c := classes(ctx, pool, "notes"); c["a"] != "read" {
		t.Errorf("a save that did not class the tools took the read class of a listed tool away: %v", c)
	}
}

// The Setup form's save sends no ToolClass: the per-tool selects (Classes) are its only control. A tool the owner (or an earlier save) classed read stays read through a save that does not
// mention it, and the select said for a tool is the class that stays. Red before the fix: a save with an empty ToolClass deleted every read row it did not re-send. Needs the database: NOT SEEN.
func TestAFormSaveWithoutAToolClassLeavesTheReadToolsAlone(t *testing.T) {
	ctx, pool, _, owner := rig(t)
	if err := mcpreg.Save(ctx, pool, owner, mcpreg.Server{Name: "site", URL: "http://127.0.0.1:1/mcp"}); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `INSERT INTO ao.mcp_tools(server_id,name,class) SELECT id,n,'write' FROM ao.mcp_servers, unnest('{get_page,update_page,seen_in_between}'::text[]) n WHERE name='site'`)
	form := mcpreg.Server{Name: "site", URL: "http://127.0.0.1:1/mcp", Tools: []string{"get_page", "update_page"}, Classes: map[string]string{"get_page": "read"}}
	if err := mcpreg.Save(ctx, pool, owner, form); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.mcp_tools SET class='read' WHERE name='seen_in_between'`) // classed by another save after this form was drawn
	if err := mcpreg.Save(ctx, pool, owner, mcpreg.Server{Name: "site", URL: "http://127.0.0.1:1/mcp", Tools: []string{"get_page", "update_page"}, Classes: map[string]string{"update_page": "write"}}); err != nil {
		t.Fatal(err)
	}
	if c := classes(ctx, pool, "site"); c["get_page"] != "read" || c["update_page"] != "write" || c["seen_in_between"] != "read" {
		t.Errorf("a form save changed a class it was not told to: %v", c)
	}
}

// A form that names a stdio server of a project's mcp.json is refused: it has no address to set, and nothing is written to it. Needs the database: NOT SEEN.
func TestASaveCannotPutAnAddressOnAStdioServer(t *testing.T) {
	ctx, pool, _, owner := rig(t)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.mcp_servers(name, transport, command, ro_strategy, require_tools) VALUES ('local','stdio','{run,it}','gateway_allowlist','{}')`); err != nil {
		t.Fatal(err)
	}
	err := mcpreg.Save(ctx, pool, owner, mcpreg.Server{Name: "local", URL: "http://127.0.0.1:1/mcp"})
	if _, ok := err.(contract.Refusal); !ok {
		t.Fatalf("got %v, want a refusal", err)
	}
	var url *string
	pool.QueryRow(ctx, `SELECT url FROM ao.mcp_servers WHERE name='local'`).Scan(&url)
	if url != nil {
		t.Errorf("a URL was set on a stdio row: %v", *url)
	}
}

// Only the current version of an environment holds a server; an old version that lists it is history.
func TestRemoveIgnoresOldEnvironmentVersions(t *testing.T) {
	ctx, pool, _, owner := rig(t)
	if err := mcpreg.Save(ctx, pool, owner, mcpreg.Server{Name: "old_ref", URL: "http://127.0.0.1:1/mcp", Tools: []string{"a"}, ToolClass: "read"}); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.env_versions SET mcp_server_ids=ARRAY[(SELECT id FROM ao.mcp_servers WHERE name='old_ref')] WHERE id=(SELECT current_version_id FROM ao.envs ORDER BY id LIMIT 1)`)
	if err := mcpreg.Remove(ctx, pool, owner, "old_ref"); err == nil || !strings.Contains(err.Error(), "environment") {
		t.Fatalf("a current version that lists a server holds it: %v", err)
	}
	pool.Exec(ctx, `WITH n AS (INSERT INTO ao.env_versions(env_id,version,image_ref,created_by) SELECT env_id,version+1,image_ref,created_by FROM ao.env_versions WHERE id=(SELECT current_version_id FROM ao.envs ORDER BY id LIMIT 1) RETURNING id, env_id)
		UPDATE ao.envs e SET current_version_id=n.id FROM n WHERE e.id=n.env_id`)
	if err := mcpreg.Remove(ctx, pool, owner, "old_ref"); err != nil {
		t.Fatalf("an old version that lists a server is history: %v", err)
	}
}
