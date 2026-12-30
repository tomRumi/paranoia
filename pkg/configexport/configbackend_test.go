package configexport_test

// The config-backend feature suite (LLD 2.3): what Export writes is what Import reads back, byte for byte, and no secret value is ever in it.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/mcpreg"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/seed/seedtest"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

func open(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := store.Open(context.Background(), dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// realistic is a database as the seed leaves it (base.json, system.json, the seed projects) with the owner's providers and models on it (seedtest), plus what only the GUI writes: a project's own rules and image recipe, a server with a
// credential template, an owner and a tool class (notes, saved by a person), an env that names it and a secret file, a filled slot, an archived agent, the ntfy address, a changed
// limit; and a server a person saved in Setup (site) next to one the memory seed wrote (memo).
func realistic(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	pool := open(t)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	seedtest.Owner(t, pool)
	for _, s := range []string{
		`INSERT INTO ao.instruction_versions(project_id,version,body_md,sha,note,created_by) SELECT id,1,'Rules of demo: keep it small & clear.','x','setup page',(SELECT id FROM ao.actors WHERE name='system') FROM ao.projects WHERE slug='demo'`,
		`INSERT INTO ao.project_image_versions(project_id,version,containerfile,build_hosts,bases,sha,created_by) SELECT id,1,E'FROM base\nRUN true && echo <ok>\n','{pkg.example.test}','{reg.example.test/base@sha256:0000000000000000000000000000000000000000000000000000000000000000}','x',(SELECT id FROM ao.actors WHERE name='system') FROM ao.projects WHERE slug='demo'`,
		`INSERT INTO ao.secret_refs(name,bao_path,bao_field,connector_only) VALUES ('demo-file','agent_orchestrator/projects/demo/file','value',true)`,
		`INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy,cred_path,cred_field,tools,all_runs,keeps,note,agent_id) VALUES ('notes','http','http://127.0.0.1:8321/mcp','no_writes','memory/{project}','token','{recall,learn}',true,true,'a notes server',(SELECT id FROM ao.agents WHERE name='engineer'))`,
		`INSERT INTO ao.mcp_tools(server_id,name,class,description) SELECT id,'recall','read','looks things up' FROM ao.mcp_servers WHERE name='notes'`,
		// the env version holds the project's skills and slot answers (0731), a server and "none"; the mirror as store.MakeEnvCurrent writes it
		`WITH v AS (UPDATE ao.env_versions ev SET slots = slots || jsonb_build_object('notes', (SELECT id FROM ao.mcp_servers WHERE name='notes'), 'browser', 'none'), skills='{demo-skill}'
			FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE ev.id=e.current_version_id AND p.slug='demo' RETURNING ev.slots, ev.skills)
		UPDATE ao.projects SET mcp_slots=(SELECT slots || '{"browser": 0}' FROM v), skills=(SELECT skills FROM v) WHERE slug='demo'`,
		`UPDATE ao.agents SET archived_at=now() WHERE name=(SELECT min(name) FROM ao.agents)`,
		`INSERT INTO ao.settings(key,value) VALUES ('ntfy_url','"https://ntfy.example.test"') ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`,
		`INSERT INTO ao.secret_refs(name,bao_path,bao_field,connector_only) VALUES ('credentials/skills-bot/token','agent_orchestrator/credentials/skills-bot','token',true)`,
		`INSERT INTO ao.skill_sources(name,kind,url,ref,credential_id,head,last_fetch_at,last_fetch_ok,last_fetch_text) VALUES
			('team','git','https://git.example.test/team/skills.git','release/1',(SELECT id FROM ao.secret_refs WHERE name='credentials/skills-bot/token'),'0123456789abcdef0123456789abcdef01234567',now(),true,'fetched'),
			('public','git','https://git.example.test/pub/skills.git','main',NULL,'',NULL,NULL,'')`,
		`UPDATE ao.skill_sources SET all_skills=true WHERE name IN ('local','team')`, // the switch "Every run gets all its skills" (0748): a git source's and local's
		`UPDATE ao.settings SET value='45' WHERE key='image_build_minutes'`,          // a limit a migration made and the owner changed: the import must not keep the default
		// the M3 integrations as their pages write them: a labelled credential, a code host with its bot token and webhook secret (and what its last check said, which is status),
		// and a project on it
		`INSERT INTO ao.secret_refs(name,bao_path,bao_field,connector_only,kind,label) VALUES ('codehosts/git-main/token','agent_orchestrator/codehosts/git-main','token',true,'tool','the bot of git-main'),
			('services/hook/secret','agent_orchestrator/services/hook','secret',true,'managed','')`,
		`INSERT INTO ao.code_hosts(name,module,web_url,api_url,bundled,host_config,token_ref_id,webhook_ref_id,bot_login,scopes,last_check_at,last_check_ok,last_check_text) VALUES
			('git-main','forgejo','http://127.0.0.1:3030','http://127.0.0.1:3030',true,'{"url_key":"forgejo_url","repo_key":"repo","token_env":"FORGEJO_TOKEN","title":"Forgejo"}',
			(SELECT id FROM ao.secret_refs WHERE name='codehosts/git-main/token'),(SELECT id FROM ao.secret_refs WHERE name='services/hook/secret'),'bot1','{write:repository}',now(),true,'ok'),
			('public-host','github','https://github.com','https://api.github.com',false,'{"url_key":"api_url","repo_key":"repo","token_env":"GITHUB_TOKEN","web_url_key":"web_url"}',NULL,NULL,'',NULL,NULL,NULL,'')`,
		`UPDATE ao.projects SET code_host_id=(SELECT id FROM ao.code_hosts WHERE name='git-main'), repo='owner1/demo', connector='forgejo',
			connector_config='{"forgejo_url":"http://127.0.0.1:3030","repo":"owner1/demo","secrets":{"FORGEJO_TOKEN":"codehosts/git-main/token"}}', webhook_ok=true, webhook_text='made', shared_places='docs/' WHERE slug='demo'`,
	} {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	var sys, person int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&sys)
	if err := pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id`).Scan(&person); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.mcp_servers SET written_by=$1 WHERE name='notes'`, person); err != nil { // the Setup form's save, with the columns it does not offer
		t.Fatal(err)
	}
	if _, err := mcpreg.Seed(ctx, pool, sys, mcpreg.Server{Name: "memo", URL: "http://127.0.0.1:8322/mcp", Tools: []string{"recall"}, ToolClass: "read", Note: "the seed's"}); err != nil {
		t.Fatal(err)
	}
	if err := mcpreg.Save(ctx, pool, person, mcpreg.Server{Name: "site", URL: "http://127.0.0.1:8323/mcp", Tools: []string{"read_page"}, ToolClass: "read", Note: "the owner's"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.mcp_servers SET project_id=(SELECT id FROM ao.projects WHERE slug='demo') WHERE name='site'`); err != nil { // a project's own tool server (0727)
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var env, srv, sec int64
	tx.QueryRow(ctx, `SELECT id FROM ao.envs WHERE name='demo'`).Scan(&env)
	tx.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name='notes'`).Scan(&srv)
	tx.QueryRow(ctx, `SELECT id FROM ao.secret_refs WHERE name='demo-file'`).Scan(&sec)
	files := []byte(`[{"secret_ref_id": ` + strconv.FormatInt(sec, 10) + `, "file_name": "notes-token", "in_ro": true}]`)
	if _, err := store.NewEnvVersion(ctx, tx, env, sys, store.EnvChange{MCP: []int64{srv}, Secrets: files, Note: "a server and a file"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `UPDATE ao.agent_versions SET model_family='opus' WHERE agent_id=(SELECT id FROM ao.agents WHERE name='engineer')`); err != nil { // a "Latest Opus" agent travels as one
		t.Fatal(err)
	}
	return pool
}

func names(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// same says each difference between two exports.
func same(t *testing.T, step string, a, b map[string][]byte) {
	t.Helper()
	for _, n := range names(a) {
		if !bytes.Equal(a[n], b[n]) {
			t.Errorf("%s differs %s:\n--- first export\n%s\n--- then\n%s", n, step, a[n], b[n])
		}
	}
	for _, n := range names(b) {
		if _, ok := a[n]; !ok {
			t.Errorf("%s appears only %s:\n%s", n, step, b[n])
		}
	}
}

// restore lays files on a fresh database (migrated by dbtest) by the install order (R29): the seed's install phase (the servers that belong to this box), the import (the owner's
// config, which may name those servers), the seed's defaults (what the files do not hold).
func restore(t *testing.T, pool *pgxpool.Pool, files map[string][]byte, root string) {
	t.Helper()
	ctx := context.Background()
	if _, err := seed.Install(ctx, pool, root); err != nil {
		t.Fatalf("the seed's install phase: %v", err)
	}
	out, err := seed.Import(ctx, pool, files)
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	t.Log("import:", out)
	if _, err := seed.Apply(ctx, pool, root, seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatalf("seed after the import: %v", err)
	}
}

// config-backend: export -> into a fresh database by the install order (migrate, the seed's install phase, import, seed) -> export gives the same files, byte for byte. Every kind of file is in the set (a
// kind that is lost on the way would only show as a missing file). The install's servers (configexport.Install) are not in the files; the seed's install phase makes them before the
// import. Every other server is, a seed-written one (memo) marked as the seed's.
func TestConfigBackendRoundTripIsByteIdentical(t *testing.T) {
	ctx := context.Background()
	a, err := configexport.Export(ctx, realistic(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"settings.json", "secret-refs.json", "skill-sources.json", "rules.json", "agents/engineer.json", "envs/demo.json", "mcp/notes.json", "mcp/site.json", "providers/" + seedtest.Key + "/provider.json",
		"providers/" + seedtest.Key + "/models.json", "workflows/skeleton.json", "projects/demo/settings.json", "projects/demo/workflow.json", "projects/demo/rules.json", "projects/demo/image.json",
		"projects/ao/settings.json", "code-hosts/git-main.json", "code-hosts/public-host.json"} {
		if _, ok := a[want]; !ok {
			t.Errorf("the export has no %s (it has %v)", want, names(a))
		}
	}
	if f := a["projects/demo/settings.json"]; !bytes.Contains(f, []byte(`"code_host": "git-main"`)) || !bytes.Contains(f, []byte(`"repo": "owner1/demo"`)) {
		t.Errorf("the project on a code host does not name it and its repository:\n%s", f)
	}
	if f := a["projects/demo/settings.json"]; !bytes.Contains(f, []byte(`"shared_places": "docs/"`)) || bytes.Contains(a["projects/ao/settings.json"], []byte(`shared_places`)) {
		t.Errorf("the shared lists are in the file of the project that names some, and in no other:\n%s", f)
	}
	if f := a["projects/ao/settings.json"]; bytes.Contains(f, []byte(`"code_host"`)) {
		t.Errorf("a project configured by hand names a code host:\n%s", f)
	}
	if f := a["code-hosts/git-main.json"]; !bytes.Contains(f, []byte(`"token": "codehosts/git-main/token"`)) || bytes.Contains(f, []byte("bot1")) {
		t.Errorf("the code host names its token, and not what its last check said:\n%s", f)
	}
	if f := a["agents/researcher.json"]; !bytes.Contains(f, []byte(`"open_web": true`)) || !bytes.Contains(f, []byte(`"no_tool_servers": true`)) || !bytes.Contains(f, []byte(`"browser": true`)) || !bytes.Contains(f, []byte(`"accept_token_exposure": false`)) {
		t.Errorf("the researcher's reach is not in the export:\n%s", f)
	}
	if f := a["mcp/memo.json"]; !bytes.Contains(f, []byte(`"seed": true`)) {
		t.Errorf("the seed-written server memo is not in the export as the seed's:\n%s", f)
	}
	for _, n := range configexport.Install {
		if _, ok := a["mcp/"+n+".json"]; ok {
			t.Errorf("the export holds the install server %s (install state)", n)
		}
	}
	fresh := open(t)
	restore(t, fresh, a, "../../seed")
	b, err := configexport.Export(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "after import and seed", a, b)
	// a second import into the same database adds nothing and changes nothing (the seed's rule: what exists is left as it is)
	if _, err := seed.Import(ctx, fresh, a); err != nil {
		t.Fatalf("second import: %v", err)
	}
	c, err := configexport.Export(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "after a second import", a, c)
}

// config-backend: what the seeds write from the box's own settings is install state, not configuration: two boxes seeded alike whose memory service has another address and whose
// vault mount differs export the same files. (`ao memory seed` writes the memory servers with AO_MEMORY_URL, pkg/provision Servers, and the memory tokens' refs under AO_BAO_MOUNT,
// pkg/provision refs; the refs are made here as refs makes them, since Namespace needs the broker.)
func TestConfigBackendInstallStateIsNotExported(t *testing.T) {
	ctx := context.Background()
	var files []map[string][]byte
	for i, box := range []struct{ url, mount string }{{"http://127.0.0.1:8321/mcp", "agent_orchestrator"}, {"http://10.0.0.7:9000/mcp", "other_mount"}} {
		pool := open(t)
		if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
			t.Fatal(err)
		}
		if err := (&provision.P{DB: pool, Mount: box.mount}).Servers(ctx, box.url); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO ao.secret_refs(name,bao_path,bao_field) VALUES ($1,$2,'run.engineer')`, "memory/ao-p-demo/run.engineer", memory.SecretPath(box.mount, "ao-p-demo")); err != nil {
			t.Fatal(err)
		}
		f, err := configexport.Export(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && len(f) == 0 {
			t.Fatal("empty export")
		}
		files = append(files, f)
	}
	same(t, "on a box with another memory address and vault mount", files[0], files[1])
}

// config-backend: configexport.Install is exactly the product's own install servers: the ones seed/system.json makes and the memory servers of pkg/provision. A server added to
// either and not to the list would be exported with this box's address; one in the list and in neither would keep an owner's server out of the files.
func TestConfigBackendInstallServersAreTheProductsOwn(t *testing.T) {
	raw, err := os.ReadFile("../../seed/system.json")
	if err != nil {
		t.Fatal(err)
	}
	var sys struct {
		MCP struct {
			Servers []struct{ Name string } `json:"servers"`
		} `json:"mcp"`
	}
	if err := json.Unmarshal(raw, &sys); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, s := range sys.MCP.Servers {
		want = append(want, s.Name)
	}
	for _, m := range provision.Mounts("x") {
		want = append(want, m.Name)
	}
	got := append([]string(nil), configexport.Install...)
	sort.Strings(want)
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("configexport.Install is %v, the product's install servers are %v", got, want)
	}
}

// config-backend (R3): a server the seed wrote is exported all the same. Before the seed split the seed wrote the owner's project servers from seed/projects/<slug>/mcp.json (no
// written_by), so on a box such as the live one the owner's target is a row no person saved; the product seed no longer holds it, so only the export carries it to a new box.
func TestConfigBackendAServerTheSeedWroteIsExported(t *testing.T) {
	ctx := context.Background()
	src := realistic(t)
	if _, err := src.Exec(ctx, `INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy) VALUES ('target_site','http','http://127.0.0.1:8324/mcp','gateway_allowlist')`); err != nil {
		t.Fatal(err)
	}
	dbtest.Slots(t, ctx, src, "demo", `slots || jsonb_build_object('target', (SELECT id FROM ao.mcp_servers WHERE name='target_site'))`)
	a, err := configexport.Export(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a["mcp/target_site.json"]; !ok {
		t.Fatalf("the export has no mcp/target_site.json (it has %v)", names(a))
	}
	fresh := open(t)
	restore(t, fresh, a, "../../seed")
	var slot string
	if err := fresh.QueryRow(ctx, `SELECT m.name FROM ao.projects p JOIN ao.mcp_servers m ON m.id=(p.mcp_slots->>'target')::bigint WHERE p.slug='demo'`).Scan(&slot); err != nil || slot != "target_site" {
		t.Errorf("after the restore the project's target slot names %q (err %v), want target_site", slot, err)
	}
}

// config-backend: the import refuses a database the seed (or a person) has already filled, in words that say the order, and changes nothing: it only adds, so it would keep the
// seed's agents and workflows and drop the versions of the files.
func TestConfigBackendImportRefusesAFilledDatabase(t *testing.T) {
	ctx := context.Background()
	a, err := configexport.Export(ctx, realistic(t))
	if err != nil {
		t.Fatal(err)
	}
	seeded := open(t)
	if _, err := seed.Apply(ctx, seeded, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	before, err := configexport.Export(ctx, seeded)
	if err != nil {
		t.Fatal(err)
	}
	out, err := seed.Import(ctx, seeded, a)
	if err == nil || !strings.Contains(err.Error(), "after `ao migrate` and before `ao seed`") {
		t.Fatalf("the import into a seeded database was not refused with the order (out %q, err %v)", out, err)
	}
	after, err := configexport.Export(ctx, seeded)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names(before) {
		if !bytes.Equal(before[n], after[n]) {
			t.Errorf("%s changed by a refused import", n)
		}
	}
	if len(after) != len(before) {
		t.Errorf("a refused import changed the set of files: %d before, %d after", len(before), len(after))
	}
}

// config-backend: who saved an MCP server survives the import. The seed (`ao memory seed`: mcpreg.Seed) replaces a server only when no person saved it (pkg/mcpreg write); after an
// import the servers a person saved are still the person's, and one the seed wrote is in the files marked as the seed's and is the seed's again on the new box.
func TestConfigBackendImportKeepsWhoSavedAServer(t *testing.T) {
	ctx := context.Background()
	a, err := configexport.Export(ctx, realistic(t))
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := a["mcp/memo.json"]; !ok || !bytes.Contains(f, []byte(`"seed": true`)) {
		t.Errorf("the export does not hold the seed's server memo as the seed's:\n%s", f)
	}
	fresh := open(t)
	if _, err := seed.Import(ctx, fresh, a); err != nil {
		t.Fatal(err)
	}
	var sys int64
	fresh.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&sys)
	for name, seedWrites := range map[string]bool{"site": false, "notes": false, "memo": true} {
		wrote, err := mcpreg.Seed(ctx, fresh, sys, mcpreg.Server{Name: name, URL: "http://127.0.0.1:8399/mcp", Tools: []string{"recall"}, ToolClass: "read", Note: "a later seed"})
		if err != nil || wrote != seedWrites {
			t.Errorf("after the import, a seed of the server %s wrote=%v (err %v), want %v: a server a person saved is the person's, one the seed wrote is the seed's", name, wrote, err, seedWrites)
		}
	}
}

// config-backend: a credential typed into a config row stops the export, which names the file, the field and the rule and never the value; nothing is rewritten. The rules: the
// password part of an address, a user name alone in a web address, a parameter named like a credential, and a setting the export does not know. A user in an ssh address is no
// credential.
func TestConfigBackendExportRefusesACredential(t *testing.T) {
	ctx := context.Background()
	const secret = "S3cr3t-VALUE-4711"
	for _, c := range []struct{ change, file, field, rule string }{
		{`INSERT INTO ao.settings(key,value) VALUES ('ntfy_url','"https://alerts:` + secret + `@ntfy.example.test/"') ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`, "settings.json", "ntfy_url", "a password"},
		{`UPDATE ao.providers SET base_url='https://` + secret + `@llm.example.test/v1' WHERE name='` + seedtest.Key + `'`, "providers/" + seedtest.Key + "/provider.json", "base_url", "a user name"},
		{`UPDATE ao.providers SET base_url='https://llm.example.test/v1?api_key=` + secret + `' WHERE name='` + seedtest.Key + `'`, "providers/" + seedtest.Key + "/provider.json", "base_url", `parameter "api_key"`},
		{`INSERT INTO ao.mcp_servers(name,transport,ro_strategy,url,written_by) VALUES ('site','http','no_writes','https://user:` + secret + `@mcp.example.test/mcp',(SELECT id FROM ao.actors WHERE name='boss'))`, "mcp/site.json", "url", "a password"},
		{`UPDATE ao.projects SET connector_config = connector_config || '{"site_url": "https://site.example.test/?Access_Token=` + secret + `"}' WHERE slug='demo'`, "projects/demo/settings.json", "connector_config.site_url", `parameter "Access_Token"`},
		{`INSERT INTO ao.settings(key,value) VALUES ('relay','"` + secret + `"')`, "settings.json", `"relay"`, "not one the export knows"},
		{`UPDATE ao.projects SET connector_config = connector_config || '{"repo": "ssh://git@git.example.test/site.git"}' WHERE slug='demo'`, "", "", ""}, // no credential: exported
	} {
		pool := open(t)
		if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
			t.Fatal(err)
		}
		seedtest.Owner(t, pool)
		for _, s := range []string{`INSERT INTO ao.actors(kind,name) VALUES ('user','boss')`, c.change} {
			if _, err := pool.Exec(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
		files, err := configexport.Export(ctx, pool)
		if c.file == "" {
			if err != nil || !bytes.Contains(files["projects/demo/settings.json"], []byte("ssh://git@git.example.test/site.git")) {
				t.Errorf("an ssh address with a user was not exported as it is (err %v)", err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: the export did not stop at a credential in %s %s", c.change, c.file, c.field)
			continue
		}
		msg := err.Error()
		for _, want := range []string{c.file, c.field, c.rule, "Nothing was exported"} {
			if !strings.Contains(msg, want) {
				t.Errorf("the refusal does not say %q: %s", want, msg)
			}
		}
		if strings.Contains(msg, secret) {
			t.Errorf("the refusal prints the value: %s", msg)
		}
		if files != nil {
			t.Errorf("a refused export returned files")
		}
	}
}

// config-backend (R29 a): owner config that names a server of the install (an env that lists deputy_tools and playwright, a project slot filled with deputy_tools) still names it
// after a restore. Those servers are not in the files (install state); the seed's install phase makes them before the import, so the import links them.
func TestConfigBackendOwnerConfigNamingAnInstallServerLinksAfterRestore(t *testing.T) {
	ctx := context.Background()
	src := realistic(t)
	var sys, env, notes, deputy, pw int64
	src.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&sys)
	src.QueryRow(ctx, `SELECT id FROM ao.envs WHERE name='demo'`).Scan(&env)
	for n, id := range map[string]*int64{"notes": &notes, "deputy_tools": &deputy, "playwright": &pw} {
		if err := src.QueryRow(ctx, `SELECT id FROM ao.mcp_servers WHERE name=$1`, n).Scan(id); err != nil {
			t.Fatalf("server %s: %v", n, err)
		}
	}
	if _, err := store.NewEnvVersion(ctx, src, env, sys, store.EnvChange{MCP: []int64{notes, deputy, pw}, Slots: map[string]environment.SlotAnswer{"ops": {Server: deputy}},
		Note: "the owner adds the install's servers"}); err != nil {
		t.Fatal(err)
	}
	a, err := configexport.Export(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"envs/demo.json"} { // its servers and its slot answers (0731)
		if !bytes.Contains(a[f], []byte(`"deputy_tools"`)) {
			t.Fatalf("%s does not name deputy_tools:\n%s", f, a[f])
		}
	}
	if _, ok := a["mcp/deputy_tools.json"]; ok {
		t.Error("the export holds deputy_tools (install state)")
	}
	fresh := open(t)
	restore(t, fresh, a, "../../seed")
	b, err := configexport.Export(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	same(t, "after a restore by the install order", a, b)
}

// config-backend (R29 b): a version the seed wrote is still the seed's after a restore, so the next product release's seed (new role text, new common rules, a changed template)
// reaches the restored box as it reaches the box it came from; a version a person saved stands on both.
func TestConfigBackendSeedUpgradesReachARestoredBox(t *testing.T) {
	ctx := context.Background()
	src := realistic(t)
	var person int64
	src.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='boss'`).Scan(&person)
	if _, err := src.Exec(ctx, `WITH cur AS (SELECT av.* FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name='reviewer'),
		nv AS (INSERT INTO ao.agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,effort,harness_name,default_env_id,permissions,note,created_by)
			SELECT agent_id,version+1,'The owner''s reviewer.','x',provider_id,model,effort,harness_name,default_env_id,permissions,'setup page',$1 FROM cur RETURNING id, agent_id)
		UPDATE ao.agents SET current_version_id=nv.id FROM nv WHERE ao.agents.id=nv.agent_id`, person); err != nil { // the Setup page's save of a version
		t.Fatal(err)
	}
	a, err := configexport.Export(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	fresh := open(t)
	restore(t, fresh, a, "../../seed")
	// the next release's seed files
	next := t.TempDir()
	if err := os.CopyFS(next, os.DirFS("../../seed")); err != nil {
		t.Fatal(err)
	}
	for f, edit := range map[string][2]string{
		"agents/engineer/instructions.md": {"", "\nA rule of the next release.\n"},
		"agents/reviewer/instructions.md": {"", "\nA rule of the next release.\n"},
		"shared/common.md":                {"", "\nA common rule of the next release.\n"},
		"graphs/skeleton.json":            {`"x": 30, "y": 20`, `"x": 31, "y": 20`},
	} {
		p := filepath.Join(next, f)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		nb := string(b) + edit[1]
		if edit[0] != "" {
			if nb = strings.Replace(string(b), edit[0], edit[1], 1); nb == string(b) {
				t.Fatalf("%s: %q not found", f, edit[0])
			}
		}
		if err := os.WriteFile(p, []byte(nb), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var after []map[string][]byte
	for _, pool := range []*pgxpool.Pool{src, fresh} {
		if _, err := seed.Apply(ctx, pool, next, seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
			t.Fatal(err)
		}
		f, err := configexport.Export(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		after = append(after, f)
	}
	for f, want := range map[string]string{"agents/engineer.json": "A rule of the next release.", "rules.json": "A common rule of the next release.", "workflows/skeleton.json": `"x": 31`} {
		if !bytes.Contains(after[0][f], []byte(want)) {
			t.Fatalf("the box the export came from did not take the release's %s (%q): the test's premise is wrong", f, want)
		}
	}
	if bytes.Contains(after[0]["agents/reviewer.json"], []byte("next release")) {
		t.Fatal("the seed moved the version a person saved")
	}
	same(t, "after the next release's seed on both boxes", after[0], after[1])
}

// m1 restore drill (2026-11-18): an export of a live box whose project workflow was saved before an evidence kind was retired (production's own project asked for scope and
// live_fact) is imported as it is, and says so; the re-export holds the same file. A kind that never existed is still refused.
func TestAnExportWithARetiredEvidenceKindIsRestoredAsItIs(t *testing.T) {
	ctx := context.Background()
	a, err := configexport.Export(ctx, realistic(t))
	if err != nil {
		t.Fatal(err)
	}
	const wf = "projects/demo/workflow.json"
	re := regexp.MustCompile(`"kind": *"(report|screenshot|diff)"`)
	loc := re.FindIndex(a[wf])
	if loc == nil {
		t.Fatalf("%s has no gate evidence to age:\n%s", wf, a[wf])
	}
	with := func(kind string) map[string][]byte {
		b := map[string][]byte{}
		for k, v := range a {
			b[k] = v
		}
		f := a[wf]
		b[wf] = append(append(append([]byte{}, f[:loc[0]]...), []byte(`"kind": "`+kind+`"`)...), f[loc[1]:]...)
		return b
	}
	old := with("live_fact")
	fresh := open(t)
	if _, err := seed.Install(ctx, fresh, "../../seed"); err != nil {
		t.Fatal(err)
	}
	out, err := seed.Import(ctx, fresh, old)
	if err != nil {
		t.Fatalf("the export of a box with a version saved before the kind was retired is refused: %v", err)
	}
	if !strings.Contains(out, "is retired") || !strings.Contains(out, "demo") {
		t.Errorf("the import does not say it kept a retired kind: %s", out)
	}
	if _, err := seed.Apply(ctx, fresh, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	b, err := configexport.Export(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(old[wf], b[wf]) {
		t.Errorf("%s is not restored as it was:\n--- exported\n%s\n--- after the restore\n%s", wf, old[wf], b[wf])
	}
	other := open(t)
	if _, err := seed.Install(ctx, other, "../../seed"); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Import(ctx, other, with("nonsense")); err == nil || !strings.Contains(err.Error(), "is not known") {
		t.Errorf("an evidence kind that never existed is imported: %v", err)
	}
}

// Design M3 §4.5 (MUST 4, Fable SHOULD 1 on #26): an imported provider's egress hosts are held to the rule Add holds a module's to: host names, no private address, at most
// 20, and none on the never list the import leaves (settings.json is written first). A refused import writes nothing; the files' own hosts round-trip.
func TestConfigBackendImportHoldsAProvidersEgressHostsToTheRule(t *testing.T) {
	ctx := context.Background()
	src := realistic(t)
	if _, err := src.Exec(ctx, `UPDATE ao.providers SET egress_hosts='{api.anthropic.com}' WHERE name='anthropic-max'`); err != nil {
		t.Fatal(err)
	}
	files, err := configexport.Export(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	const pf = "providers/anthropic-max/provider.json"
	with := func(hosts []string, never string) map[string][]byte {
		out := map[string][]byte{}
		for k, v := range files {
			out[k] = v
		}
		var p map[string]any
		json.Unmarshal(files[pf], &p)
		p["egress_hosts"] = hosts
		out[pf], _ = json.Marshal(p)
		if never != "" {
			var st map[string]any
			json.Unmarshal(files["settings.json"], &st)
			st["egress_never_hosts"] = json.RawMessage(never)
			out["settings.json"], _ = json.Marshal(st)
		}
		return out
	}
	many := make([]string, 21)
	for i := range many {
		many[i] = "h" + strconv.Itoa(i) + ".example.com"
	}
	for name, c := range map[string]struct {
		hosts []string
		never string
		says  string
	}{
		"a private address": {[]string{"10.0.0.5"}, "", "private address"},
		"not a host name":   {[]string{"https://api.anthropic.com/v1"}, "", "not a host name"},
		"21 hosts":          {many, "", "at most 20"},
		"on the never list": {[]string{"api.anthropic.com"}, `[".anthropic.com"]`, "on the never list"},
	} {
		dst := open(t)
		_, err := seed.Import(ctx, dst, with(c.hosts, c.never))
		if err == nil || !strings.Contains(err.Error(), "REFUSED") || !strings.Contains(err.Error(), "anthropic-max") || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: want a refusal naming the provider and saying %q, got %v", name, c.says, err)
		}
		var n int
		dst.QueryRow(ctx, `SELECT count(*) FROM ao.providers`).Scan(&n)
		if n != 0 {
			t.Errorf("%s: a refused import wrote %d providers", name, n)
		}
	}
	dst := open(t)
	if _, err := seed.Import(ctx, dst, files); err != nil {
		t.Fatalf("the files' own hosts: %v", err)
	}
	var got []string
	dst.QueryRow(ctx, `SELECT egress_hosts FROM ao.providers WHERE name='anthropic-max'`).Scan(&got)
	if len(got) != 1 || got[0] != "api.anthropic.com" {
		t.Fatalf("the hosts after the import: %v", got)
	}
}
