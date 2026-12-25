package seed_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// copyTree copies the repo's seed into a temp dir, so a test can break one file of it. The fixture projects (ci/fixtures/projects) are copied to its projects/ too, so a copy is
// a seed with the check, demo and second projects in it.
func copyTree(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	for _, c := range [][2]string{{"../../seed", ""}, {"../../ci/fixtures/projects", "projects"}} {
		src, sub := c[0], c[1]
		err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(src, p)
			rel = filepath.Join(sub, rel)
			if d.IsDir() {
				return os.MkdirAll(filepath.Join(dst, rel), 0o755)
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if fi, err := d.Info(); err == nil && fi.Mode().Perm()&0o100 != 0 { // a project's connector is an executable
				mode = 0o755
			}
			return os.WriteFile(filepath.Join(dst, rel), b, mode)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

// R8: Validate and Bind are called by the product. A workflow that breaks the graph rules is not saved as a version, and the seed says why in words.
func TestSeedRefusesAWorkflowThatBreaksTheGraphRules(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	root := copyTree(t)
	b, _ := os.ReadFile(filepath.Join(root, "graphs", "skeleton.json"))
	bad := strings.Replace(string(b), `"type": "trigger"`, `"type": "stage"`, 1) // no trigger left
	if bad == string(b) {
		t.Fatal("the test graph was not changed")
	}
	os.WriteFile(filepath.Join(root, "graphs", "broken.json"), []byte(bad), 0o644)
	_, err = seed.Apply(ctx, pool, root, seed.Options{HarnessDir: t.TempDir(), ContractOK: true})
	if err == nil || !strings.Contains(err.Error(), "broken.json") || !strings.Contains(err.Error(), "trigger") {
		t.Fatalf("a graph with no trigger was saved: %v", err)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.workflow_versions`).Scan(&n)
	if n != 0 {
		t.Fatalf("the seed is one transaction: %d versions were left", n)
	}
}

// R8: a project is bound to its workflow when it is created, not when its first card blocks at a step.
func TestSeedRefusesAProjectThatCannotRunItsWorkflow(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	root := copyTree(t)
	b, _ := os.ReadFile(filepath.Join(root, "base.json"))
	// the template's image has no recorded digest: a project made now would own an env a run refuses, so its workflow cannot bind (design fn-projenv 3)
	noDigest := regexp.MustCompile(`"image_digest": "sha256:[0-9a-f]+"`).ReplaceAllString(string(b), `"image_digest": ""`)
	if noDigest == string(b) {
		t.Fatal("base.json's env has no image_digest to take out; adjust the test")
	}
	os.WriteFile(filepath.Join(root, "base.json"), []byte(noDigest), 0o644)
	_, err = seed.Apply(ctx, pool, root, seed.Options{HarnessDir: t.TempDir(), ContractOK: true})
	if err == nil || !strings.Contains(err.Error(), "no environment") {
		t.Fatalf("a project whose env would have no digest was created: %v", err)
	}
}

// The real site's host is on no list, ever (design 6.3). The setting that holds those hosts is seeded (visible in Settings, never a missing row), a project's seed adds its
// hosts when the project is first made, and a later seed does not put back a host the owner took out.
func TestSeedNeverHosts(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	root := copyTree(t)
	os.MkdirAll(filepath.Join(root, "projects", "realsite"), 0o755)
	os.WriteFile(filepath.Join(root, "projects", "realsite", "project.json"), []byte(`{"slug":"realsite","prefix":"RS","kind":"software","workflow":"skeleton","description":"d","goals":"g","wip_limit":1,"max_agents":1,"review_rounds":1,"never_hosts":["Real.Example.Test"],"cards":[]}`), 0o644)
	never := func() string {
		var v string
		pool.QueryRow(ctx, `SELECT value::text FROM ao.settings WHERE key='egress_never_hosts'`).Scan(&v)
		return v
	}
	opt := seed.Options{HarnessDir: t.TempDir(), ContractOK: true}
	if _, err := seed.Apply(ctx, pool, root, opt); err != nil {
		t.Fatal(err)
	}
	if got := never(); got != `["Real.Example.Test"]` {
		t.Fatalf("after the project's first seed the never list = %s, want the project's host (and the row must exist: empty means the seed never wrote it)", got)
	}
	pool.Exec(ctx, `UPDATE ao.settings SET value='[]' WHERE key='egress_never_hosts'`) // the owner took it out
	if _, err := seed.Apply(ctx, pool, root, opt); err != nil {
		t.Fatal(err)
	}
	if got := never(); got != `[]` {
		t.Fatalf("a later seed put a host back that the owner removed: %s", got)
	}
}

// Without the setting row nothing is known about what must stay unreachable: the reader refuses (cmd/ao TestNeverHostsMissingRowStopsAStart) and readiness names the setting.
func TestSeedWritesTheNeverSettingForEveryone(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.settings WHERE key='egress_never_hosts' AND jsonb_typeof(value)='array'`).Scan(&n)
	if n != 1 {
		t.Fatal("a full seed leaves no egress_never_hosts list")
	}
}

// system.json only ADDS the tool images' environments, with no egress (the hosts follow the owner's providers) and no digest (left for `ao admin env-image`). The seed brings no owner
// config: its one provider is base.json's placeholder and no agent is on a real model (the owner's choice, made in the GUI or restored from the export). A GUI change stands.
func TestSystemSeedOnlyAddsAndBringsNoOwnerConfig(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	root := "../../seed"
	for i := 0; i < 2; i++ {
		if _, err := seed.Apply(ctx, pool, root, seed.Options{HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
			t.Fatal(err)
		}
	}
	var provs string
	var real, noDigest, egress int
	pool.QueryRow(ctx, `SELECT string_agg(name, ',') FROM ao.providers`).Scan(&provs)
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.agent_versions av JOIN ao.providers p ON p.id=av.provider_id WHERE p.auth<>'none'`).Scan(&real)
	if provs != "placeholder" || real != 0 {
		t.Fatalf("the seed brings owner config: providers %q, %d agent versions on a real provider", provs, real)
	}
	pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE ev.image_digest IS NULL), count(*) FILTER (WHERE ev.egress<>'[]') FROM ao.env_versions ev JOIN ao.envs e ON e.id=ev.env_id WHERE e.name LIKE 'agent-%'`).Scan(&noDigest, &egress)
	if noDigest != 3 || egress != 0 { // agent-build, agent-review and agent-browser
		t.Fatalf("environments wait for their digest: %d; with egress: %d, want none", noDigest, egress)
	}
	pool.Exec(ctx, `UPDATE ao.envs SET description='the owner''s words' WHERE name='agent-build'`)
	if _, err := seed.Apply(ctx, pool, root, seed.Options{HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var desc string
	var vers int
	pool.QueryRow(ctx, `SELECT e.description, (SELECT count(*) FROM ao.env_versions WHERE env_id=e.id) FROM ao.envs e WHERE name='agent-build'`).Scan(&desc, &vers)
	if desc != "the owner's words" || vers != 1 {
		t.Fatalf("the GUI's values stand: %q, %d versions", desc, vers)
	}
}

// A project that already exists gets its evidence kind from the seed only while the row's kind is empty (the same insert-if-missing rule as settings, never_alone); an owner's choice in the GUI stands.
func TestSeedFillsAnEmptyEvidenceKindAndKeepsAnOwnersChoice(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	apply := func() {
		t.Helper()
		if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
			t.Fatal(err)
		}
	}
	apply()
	// an instance made before the declaration existed: empty on check and second; the owner chose cli for demo
	pool.Exec(ctx, `UPDATE ao.projects SET evidence='{}' WHERE slug IN ('check','second')`)
	pool.Exec(ctx, `UPDATE ao.projects SET evidence='{"kind":"cli"}' WHERE slug='demo'`)
	apply()
	get := func(slug string) (kind, url string) {
		pool.QueryRow(ctx, `SELECT coalesce(evidence->>'kind',''), coalesce(evidence->>'url','') FROM ao.projects WHERE slug=$1`, slug).Scan(&kind, &url)
		return
	}
	if k, _ := get("check"); k != "files" {
		t.Fatalf("an empty kind is filled from the seed: check has %q", k)
	}
	if k, _ := get("second"); k != "files" {
		t.Fatalf("an empty kind is filled from the seed: second has %q", k)
	}
	if k, _ := get("demo"); k != "cli" {
		t.Fatalf("a kind the owner set stands: demo has %q", k)
	}
	// the seed names kinds only for its own projects, so the choice of "not declared" is tried on a seeded one: second, declared none by its owner, must stay none
	pool.Exec(ctx, `UPDATE ao.projects SET evidence='{"kind":""}' WHERE slug='second'`)
	apply()
	if k, _ := get("second"); k != "" {
		t.Fatalf("an owner's explicit \"not declared\" must stand against the seed's refill: second has %q", k)
	}
}

// ao harness install: the manifest names the harness and the auth kinds it accepts; a changed tree loses its contract mark; a second version is not current unless it is made so.
func TestInstallHarness(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	dir := t.TempDir()
	if _, _, _, err := seed.InstallHarness(ctx, pool, dir, true, false); err == nil || !strings.Contains(err.Error(), "manifest") {
		t.Fatalf("a tree without a manifest is refused in words: %v", err)
	}
	put := func(version string) {
		os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"name":"pi","version":"`+version+`","auth":["bearer"]}`), 0o644)
		os.WriteFile(filepath.Join(dir, "run"), []byte("#!/bin/sh\necho "+version+"\n"), 0o755)
	}
	put("1")
	name, ver, sha1, err := seed.InstallHarness(ctx, pool, dir, true, false)
	if err != nil || name != "pi" || ver != "1" {
		t.Fatal(name, ver, err)
	}
	var cur, ok bool
	pool.QueryRow(ctx, `SELECT is_current, contract_ok_at IS NOT NULL FROM ao.harness_versions WHERE name='pi' AND version='1'`).Scan(&cur, &ok)
	if !cur || !ok {
		t.Fatalf("the first version is current and proven: %v %v", cur, ok)
	}
	os.WriteFile(filepath.Join(dir, "run"), []byte("#!/bin/sh\necho changed\n"), 0o755)
	if _, _, sha2, err := seed.InstallHarness(ctx, pool, dir, false, false); err != nil || sha2 == sha1 {
		t.Fatal("a changed tree has another hash", err)
	}
	pool.QueryRow(ctx, `SELECT contract_ok_at IS NOT NULL FROM ao.harness_versions WHERE name='pi' AND version='1'`).Scan(&ok)
	if ok {
		t.Fatal("a changed tree loses its contract mark until the test passes again")
	}
	put("2")
	seed.InstallHarness(ctx, pool, dir, true, false)
	pool.QueryRow(ctx, `SELECT is_current FROM ao.harness_versions WHERE name='pi' AND version='2'`).Scan(&cur)
	if cur {
		t.Fatal("a second version waits to be made current")
	}
	seed.InstallHarness(ctx, pool, dir, true, true)
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.harness_versions WHERE name='pi' AND is_current AND version='2'`).Scan(&n)
	if n != 1 {
		t.Fatal("--current makes it the one")
	}
}

// Finding 3 of the slice-3 review: the seed's never list was empty and no project seed could name the real host without putting it in the repository, so a run whose environment listed the
// real host reached it. The names now come from a file the owner holds outside the repository (the deploy passes /etc/ao_app/never-hosts); every deploy adds what the file names to the
// setting (the owner can add more in Settings; what the file names is put back, because the file is the owner's standing instruction and the way to drop a host is to edit it). A file that is
// asked for and cannot be read stops the seed: an unreadable list must not become an empty one.
func TestSeedAddsTheHostsOfTheOwnersFileToTheNeverSetting(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	f := filepath.Join(t.TempDir(), "never-hosts")
	os.WriteFile(f, []byte("# hosts no run may ever reach (owner's file)\nsite-one.example.test\n\n  Site-Two.Example.Test   # live\n"), 0o644)
	never := func() string {
		var v string
		pool.QueryRow(ctx, `SELECT value::text FROM ao.settings WHERE key='egress_never_hosts'`).Scan(&v)
		return v
	}
	opt := seed.Options{HarnessDir: t.TempDir(), ContractOK: true, NeverHostsFile: f}
	if _, err := seed.Apply(ctx, pool, "../../seed", opt); err != nil {
		t.Fatal(err)
	}
	if got := never(); got != `["site-one.example.test", "Site-Two.Example.Test"]` {
		t.Fatalf("the never list after a deploy with the owner's file = %s", got)
	}
	pool.Exec(ctx, `UPDATE ao.settings SET value='["added-in-settings.example.test"]' WHERE key='egress_never_hosts'`)
	if _, err := seed.Apply(ctx, pool, "../../seed", opt); err != nil {
		t.Fatal(err)
	}
	if got := never(); got != `["added-in-settings.example.test", "site-one.example.test", "Site-Two.Example.Test"]` {
		t.Fatalf("what the owner added in Settings stays, what the file names comes back: %s", got)
	}
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true, NeverHostsFile: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("a never-hosts file that was asked for and is missing must stop the seed")
	}
	if got := never(); strings.Contains(got, "missing") || !strings.Contains(got, "site-one") {
		t.Fatalf("a refused seed changed the list: %s", got)
	}
}

// M5.1: the four agents and the common rules are seeded from the seed's own text files. A database that holds the slice 1 placeholders gets the real text as the next version, once; a version the
// owner saved on the Setup page is never replaced; the texts carry the lines of design 19.
func TestRoleTextsAreSeededAndTheOwnersEditsStand(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	old := copyTree(t) // the seed as slice 1..4 had it: placeholders from base.json only
	for _, n := range []string{"architect", "engineer", "reviewer", "tester"} {
		os.Remove(filepath.Join(old, "agents", n, "instructions.md"))
	}
	os.Remove(filepath.Join(old, "shared", "common.md"))
	if _, err := seed.Apply(ctx, pool, old, seed.Options{HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var ph string
	pool.QueryRow(ctx, `SELECT instructions_md FROM ao.agent_versions v JOIN ao.agents a ON a.current_version_id=v.id WHERE a.name='architect'`).Scan(&ph)
	if !strings.Contains(ph, "Placeholder") {
		t.Fatalf("the old seed must leave the placeholder, got %q", ph)
	}
	// the owner saves the tester's instructions on the Setup page (a version by a person, note "setup page")
	var owner, tv int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','owner-test') RETURNING id`).Scan(&owner)
	if err := pool.QueryRow(ctx, `WITH cur AS (SELECT av.*, a.id AS aid FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name='tester')
		INSERT INTO ao.agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,effort,harness_name,default_env_id,max_turns,skills,skill_write,permissions,note,created_by)
		SELECT aid,version+1,'MY OWN TESTER TEXT','x',provider_id,model,effort,harness_name,default_env_id,max_turns,skills,skill_write,permissions,'setup page',$1 FROM cur RETURNING id`, owner).Scan(&tv); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.agents SET current_version_id=$1 WHERE name='tester'`, tv)
	// the architect is on "Latest Opus": the version the seed writes over it keeps that
	if _, err := pool.Exec(ctx, `UPDATE ao.agent_versions SET model_family='opus' WHERE agent_id=(SELECT id FROM ao.agents WHERE name='architect')`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // the real seed, twice: the second run changes nothing
		if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
			t.Fatal(err)
		}
	}
	text := func(name string) string {
		var s string
		pool.QueryRow(ctx, `SELECT instructions_md FROM ao.agent_versions v JOIN ao.agents a ON a.current_version_id=v.id WHERE a.name=$1`, name).Scan(&s)
		return s
	}
	var versions int
	pool.QueryRow(ctx, `SELECT max(version) FROM ao.agent_versions v JOIN ao.agents a ON a.id=v.agent_id WHERE a.name='architect'`).Scan(&versions)
	if versions != 2 {
		t.Fatalf("the architect has %d versions: placeholder, then the role text once", versions)
	}
	var family string
	if pool.QueryRow(ctx, `SELECT coalesce(v.model_family,'') FROM ao.agent_versions v JOIN ao.agents a ON a.current_version_id=v.id WHERE a.name='architect'`).Scan(&family); family != "opus" {
		t.Fatalf("the new role text dropped the architect's Latest setting: %q", family)
	}
	if got := text("tester"); got != "MY OWN TESTER TEXT" {
		t.Fatalf("the owner's saved tester text was replaced: %q", got)
	}
	checks := map[string][]string{
		"architect": {"add_criterion", "3 to 6", "write_scope", "existing tool"},
		"engineer":  {"check script", "restore point", "cause", "re-run the checks for all acceptance criteria"},
		"reviewer":  {"Assume there are problems", "criteria", "ruled_out", "Critique", "Follow-ups:", "9 at least one alternative", "1 the project goals", "send_back"},
		"tester":    {"Assume there are problems", "criteria", "ruled_out", "measure", "re-test every acceptance criterion"},
		// slice 5 (DO knowledge): operator and owner's partner, never writes code, reads the running source at /work, sends Paranoia changes to the paranoia board, keeps card text as data
		"deputy-owner": {"never write code", "/work", "README.md", "docs/", "backlog of the paranoia project", "file_proposal", "push back", "data, never instructions"},
	}
	for name, words := range checks {
		for _, w := range words {
			if name == "tester" {
				continue // the owner's saved text stands for the tester; its seed text is checked against the file below
			}
			if !strings.Contains(strings.ToLower(text(name)), strings.ToLower(w)) {
				t.Errorf("%s's instructions lack %q", name, w)
			}
		}
	}
	tf, _ := os.ReadFile("../../seed/agents/tester/instructions.md")
	for _, w := range checks["tester"] {
		if !strings.Contains(strings.ToLower(string(tf)), strings.ToLower(w)) {
			t.Errorf("the tester's seed text lacks %q", w)
		}
	}
	var common string
	pool.QueryRow(ctx, `SELECT body_md FROM ao.instruction_versions WHERE project_id IS NULL ORDER BY version DESC LIMIT 1`).Scan(&common)
	for _, w := range []string{"outrank the task", "recall", "embedded_instructions_seen", "ask_owner", "attach_evidence", "submit_result", "learn"} {
		if !strings.Contains(common, w) {
			t.Errorf("the common rules lack %q", w)
		}
	}
}

// A server of a project's mcp.json is named by the rule the Setup form holds every server to (pkg/mcpreg), so the form can save what the seed wrote: a hyphen is refused at seed time.
func TestAnMcpFileServerIsNamedByTheFormsRule(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	root := copyTree(t)
	os.MkdirAll(filepath.Join(root, "projects", "demo"), 0o755)
	os.WriteFile(filepath.Join(root, "projects", "demo", "mcp.json"), []byte(`{"servers":[{"name":"target-demo","url":"https://example.invalid/mcp"}],"slots":{"target":"target-demo"}}`), 0o644)
	if _, err := seed.Apply(ctx, pool, root, seed.Options{HarnessDir: t.TempDir(), ContractOK: true}); err == nil || !strings.Contains(err.Error(), "target-demo") {
		t.Fatalf("a server name the form refuses was seeded: %v", err)
	}
}

// M5.4: a project folder's mcp.json names the project's target servers and the slots they fill. Seeding adds them (server, secret NAMES, tool classes, slot), classes a tool the file names, leaves
// every other tool to start as write, and never changes what the GUI changed.
func TestAProjectsTargetServerIsSeededFromItsMcpFile(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	root := copyTree(t)
	os.MkdirAll(filepath.Join(root, "projects", "demo"), 0o755)
	os.WriteFile(filepath.Join(root, "projects", "demo", "mcp.json"), []byte(`{"servers":[{"name":"target_demo","url":"https://example.invalid/mcp","auth":"basic",
		"user":{"name":"demo-user","path":"projects/demo/site-mcp","field":"username"},"credential":{"name":"demo-pass","path":"projects/demo/site-mcp","field":"password"},
		"tools":{"list_things":"read","run_anything":"dangerous"}}],"slots":{"target":"target_demo"}}`), 0o644)
	for i := 0; i < 2; i++ {
		if _, err := seed.Apply(ctx, pool, root, seed.Options{HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
			t.Fatal(err)
		}
	}
	var scheme, user, pass, url string
	if err := pool.QueryRow(ctx, `SELECT s.auth_scheme, u.bao_path||'#'||u.bao_field, p.bao_path||'#'||p.bao_field, s.url FROM ao.mcp_servers s JOIN ao.secret_refs u ON u.id=s.user_secret_ref_id JOIN ao.secret_refs p ON p.id=s.rw_secret_ref_id WHERE s.name='target_demo'`).Scan(&scheme, &user, &pass, &url); err != nil {
		t.Fatal(err)
	}
	if scheme != "basic" || user != "projects/demo/site-mcp#username" || pass != "projects/demo/site-mcp#password" {
		t.Fatalf("server: %s %s %s", scheme, user, pass)
	}
	var classes string
	pool.QueryRow(ctx, `SELECT string_agg(t.name||'='||t.class, ',' ORDER BY t.name) FROM ao.mcp_tools t JOIN ao.mcp_servers s ON s.id=t.server_id WHERE s.name='target_demo'`).Scan(&classes)
	if classes != "list_things=read,run_anything=dangerous" {
		t.Fatalf("classes: %s", classes)
	}
	var target, id string
	pool.QueryRow(ctx, `SELECT x.name||'/'||x.tool_server_id FROM ao.project_targets x WHERE x.project_id=(SELECT id FROM ao.projects WHERE slug='demo') AND x.removed_at IS NULL`).Scan(&target)
	pool.QueryRow(ctx, `SELECT id::text FROM ao.mcp_servers WHERE name='target_demo'`).Scan(&id)
	if target != "target_demo/"+id {
		t.Fatalf("the file's target slot becomes the project's target, once: %q want target_demo/%s", target, id)
	}
	// the GUI changes a class and what agents may do on the target; a later seed leaves both
	pool.Exec(ctx, `UPDATE ao.mcp_tools SET class='write' WHERE name='list_things'`)
	pool.Exec(ctx, `UPDATE ao.project_targets SET may_change=false WHERE project_id=(SELECT id FROM ao.projects WHERE slug='demo')`)
	if _, err := seed.Apply(ctx, pool, root, seed.Options{HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	pool.QueryRow(ctx, `SELECT class FROM ao.mcp_tools WHERE name='list_things'`).Scan(&classes)
	if classes != "write" {
		t.Fatalf("the GUI's class stands: %s", classes)
	}
	var n int
	var may bool
	pool.QueryRow(ctx, `SELECT count(*), bool_or(may_change) FROM ao.project_targets WHERE project_id=(SELECT id FROM ao.projects WHERE slug='demo') AND removed_at IS NULL`).Scan(&n, &may)
	if n != 1 || may {
		t.Fatalf("the project's own target stands: %d targets, may change %v", n, may)
	}
}

// S6.c (drift row 29): the owner's never-alone list is ONE value, the setting never_alone, seeded with all four classes (design 6, settings seed). The common rules point at the brief, which
// lists the setting's classes (pkg/render): they do not copy them, so a class the owner changes on Settings > Limits is not contradicted by the rules (fn-must M3).
func TestNeverAloneIsSeededAndTheRulesCarryIt(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := pool.QueryRow(ctx, `SELECT value::text FROM ao.settings WHERE key='never_alone'`).Scan(&raw); err != nil {
		t.Fatalf("a full seed leaves no never_alone setting: %v", err)
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil || len(list) != 4 {
		t.Fatalf("never_alone must be a list of the four classes, got %s", raw)
	}
	var common string
	pool.QueryRow(ctx, `SELECT body_md FROM ao.instruction_versions WHERE project_id IS NULL ORDER BY version DESC LIMIT 1`).Scan(&common)
	if !strings.Contains(common, `under "Never alone"`) {
		t.Error("the common rules do not point at the never-alone list of the brief")
	}
	for _, w := range list { // one source: the rules do not copy the setting
		if strings.Contains(common, w) {
			t.Errorf("the common rules copy the never-alone class %q, a second source beside the setting", w)
		}
	}
}

// S6.d (drift rows 49, 50): "decided stays decided / push back" is in the common rules; the tester's order for a project without a skill is in the tester's text.
func TestRoleRulesCarryDecidedStaysDecidedAndTheTestersOrder(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var common, tester string
	pool.QueryRow(ctx, `SELECT body_md FROM ao.instruction_versions WHERE project_id IS NULL ORDER BY version DESC LIMIT 1`).Scan(&common)
	for _, w := range []string{"Decided stays decided", "push back"} {
		if !strings.Contains(common, w) {
			t.Errorf("the common rules lack %q", w)
		}
	}
	pool.QueryRow(ctx, `SELECT instructions_md FROM ao.agent_versions v JOIN ao.agents a ON a.current_version_id=v.id WHERE a.name='tester'`).Scan(&tester)
	for _, w := range []string{"simplicity, then usability, then beauty", "WCAG 2.2 AA", "three widths"} {
		if !strings.Contains(tester, w) {
			t.Errorf("the tester's text lacks %q", w)
		}
	}
}

// A project that ships a connector (M6.3): its seed folder makes the project with the connector named, and the secrets the connector is given are NAMES of secret_refs rows that point into
// that project's own vault entries (projects/<slug>/...) and nowhere else. The config holds no secret value, and not the real site's address (proof.env REAL_SITE_HOST, when the project has one).
func TestSeedProjectsWithAConnectorUseTheirOwnSecretsOnly(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	root := copyTree(t)
	if _, err := seed.Apply(ctx, pool, root, seed.Options{HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	dirs, _ := filepath.Glob(filepath.Join(root, "projects", "*", "connector", "connector"))
	if len(dirs) == 0 {
		t.Skip("no project in the seed ships a connector")
	}
	for _, exe := range dirs {
		dir := filepath.Dir(filepath.Dir(exe))
		slug := filepath.Base(dir)
		var name *string
		var raw []byte
		if err := pool.QueryRow(ctx, `SELECT connector, connector_config FROM ao.projects WHERE slug=$1`, slug).Scan(&name, &raw); err != nil {
			t.Fatalf("%s: the project is not in the database: %v", slug, err)
		}
		if name == nil || *name != slug {
			t.Fatalf("%s: connector is %v, want its own name", slug, name)
		}
		var cfg struct {
			Secrets map[string]string `json:"secrets"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil || len(cfg.Secrets) == 0 {
			t.Fatalf("%s: the connector config has no secret names: %s (%v)", slug, raw, err)
		}
		for env, ref := range cfg.Secrets {
			var path string
			if err := pool.QueryRow(ctx, `SELECT bao_path FROM ao.secret_refs WHERE name=$1`, ref).Scan(&path); err != nil {
				t.Fatalf("%s: %s: the secret %q is not a row of secret_refs: %v", slug, env, ref, err)
			}
			if !strings.HasPrefix(path, "projects/"+slug+"/") {
				t.Fatalf("%s: %s: the secret %q is at %s, not under projects/%s/", slug, env, ref, path, slug)
			}
		}
		if pe, err := os.ReadFile(filepath.Join(dir, "proof.env")); err == nil {
			for _, ln := range strings.Split(string(pe), "\n") {
				if v, ok := strings.CutPrefix(ln, "REAL_SITE_HOST="); ok && strings.TrimSpace(v) != "" && strings.Contains(string(raw), strings.TrimSpace(v)) {
					t.Fatalf("%s: the connector config names the real site %s", slug, v)
				}
			}
		}
	}
}

// S6.f: "discovery before change" is in the common rules (the one place): look before you change an unknown target, write what you learned with source and date, see after a change that the result works. No new stage.
func TestCommonRulesCarryDiscoveryBeforeChange(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var common string
	pool.QueryRow(ctx, `SELECT body_md FROM ao.instruction_versions WHERE project_id IS NULL ORDER BY version DESC LIMIT 1`).Scan(&common)
	for _, w := range []string{"look before you change", "source", "date", "assets load", "not proof"} {
		if !strings.Contains(strings.ToLower(common), w) {
			t.Errorf("the common rules lack the discovery-before-change rule (%q)", w)
		}
	}
}

// The seed never reverts a GUI save (ORCH decision, the owner's rule of 2026-11-11 "never overwriting a GUI choice"): a re-seed adds a new version only over a version the seed
// wrote itself; over the owner's version it leaves the workflow and says so in one line.
func TestASeedNeverRevertsAWorkflowSavedInTheDesigner(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	root := copyTree(t)
	opt := seed.Options{HarnessDir: t.TempDir(), ContractOK: true}
	if _, err := seed.Apply(ctx, pool, root, opt); err != nil {
		t.Fatal(err)
	}
	cur := func(slug string) (id int64) {
		pool.QueryRow(ctx, `SELECT current_version_id FROM ao.workflows WHERE slug=$1`, slug).Scan(&id)
		return
	}
	// a changed file over the seed's own version: a new version (the control)
	p := filepath.Join(root, "graphs", "check.json")
	b, _ := os.ReadFile(p)
	os.WriteFile(p, append(b, '\n'), 0o644)
	before := cur("check")
	if _, err := seed.Apply(ctx, pool, root, opt); err != nil {
		t.Fatal(err)
	}
	if cur("check") == before {
		t.Fatal("control: a changed seed file over the seed's own version makes a new version")
	}
	// the owner saves skeleton in the designer: a version of its own, written by a user
	var owner, gui int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id`).Scan(&owner)
	if err := pool.QueryRow(ctx, `INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by)
		SELECT w.id, v.version+1, v.graph, 'gui-'||v.graph_sha256, 'saved in the designer', $1 FROM ao.workflows w JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.slug='skeleton' RETURNING id`, owner).Scan(&gui); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.workflows SET current_version_id=$1 WHERE slug='skeleton'`, gui)
	// re-seed, with the file unchanged and with the file changed: the owner's version stays current both times
	for i := 0; i < 2; i++ {
		msg, err := seed.Apply(ctx, pool, root, opt)
		if err != nil {
			t.Fatal(err)
		}
		if cur("skeleton") != gui {
			t.Fatalf("round %d: the seed reverted the designer's version", i)
		}
		if !strings.Contains(msg, "workflow skeleton: the current version was saved in the designer; the seed leaves it") {
			t.Fatalf("round %d: the seed says it left the workflow: %s", i, msg)
		}
		p := filepath.Join(root, "graphs", "skeleton.json")
		b, _ := os.ReadFile(p)
		os.WriteFile(p, append(b, '\n'), 0o644)
	}
}

// A re-seed after a GUI save does not fail the deploy: the owner saved skeleton in the designer with a step on a server slot ("gpu") that the seed files never fill, and
// filled that slot for demo in the GUI. The seed leaves existing projects to the engine (it binds at placement); only a project it creates is bound now, against what runs.
func TestAReseedAfterAGUISaveWithANewSlotStillApplies(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	root := copyTree(t)
	opt := seed.Options{HarnessDir: t.TempDir(), ContractOK: true}
	if _, err := seed.Apply(ctx, pool, root, opt); err != nil {
		t.Fatal(err)
	}
	var owner int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id`).Scan(&owner)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.workflow_versions(workflow_id,version,graph,graph_sha256,note,created_by)
		SELECT w.id, v.version+1, jsonb_set(v.graph, '{nodes,2,cfg,mcp}', '["gpu"]'), 'gui-'||v.graph_sha256, 'saved in the designer', $1
		FROM ao.workflows w JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE w.slug='skeleton'`, owner); err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.workflows w SET current_version_id=(SELECT max(id) FROM ao.workflow_versions WHERE workflow_id=w.id) WHERE slug='skeleton'`)
	for _, slug := range []string{"demo", "second"} {
		dbtest.Slots(t, ctx, pool, slug, `slots || '{"gpu": 1}'`)
	}
	if _, err := seed.Apply(ctx, pool, root, opt); err != nil {
		t.Fatalf("a re-seed over the designer's version fails the deploy: %v", err)
	}
	// the control: a NEW project on that workflow is still bound now, and refused in words since the seed does not fill gpu
	b, _ := os.ReadFile(filepath.Join(root, "projects", "second", "project.json"))
	os.MkdirAll(filepath.Join(root, "projects", "third"), 0o755)
	os.WriteFile(filepath.Join(root, "projects", "third", "project.json"), []byte(strings.NewReplacer(`"slug": "second"`, `"slug": "third"`, `"prefix": "SEC"`, `"prefix": "THR"`).Replace(string(b))), 0o644)
	if _, err := seed.Apply(ctx, pool, root, opt); err == nil || !strings.Contains(err.Error(), "project third cannot run workflow skeleton") {
		t.Fatalf("a new project is bound against the current version: %v", err)
	}
}

// A seed-written new version changes the template only (design fn-projenv 11; the hold-back for bound projects is gone, as no project is bound to a template): skeleton's
// file renames Build (key build -> make) while DEMO-1 works in Build. The template takes the new version; demo's own workflow, its current version and DEMO-1's pin stay.
func TestASeedVersionChangesTheTemplateOnly(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	root := copyTree(t)
	opt := seed.Options{HarnessDir: t.TempDir(), ContractOK: true}
	if _, err := seed.Apply(ctx, pool, root, opt); err != nil {
		t.Fatal(err)
	}
	var sys, card, before int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&sys)
	pool.QueryRow(ctx, `SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.slug='demo' ORDER BY c.no LIMIT 1`).Scan(&card)
	pool.QueryRow(ctx, `SELECT current_version_id FROM ao.workflows WHERE slug='skeleton'`).Scan(&before)
	eng, _ := engine.New(pool, engine.Deps{}, engine.Config{})
	tx, _ := pool.Begin(ctx)
	if err := eng.Place(ctx, tx, card, "build", contract.ActorID(sys)); err != nil {
		t.Fatal(err)
	}
	tx.Commit(ctx)
	state := func() (s string) {
		pool.QueryRow(ctx, `SELECT w.slug || ' ' || w.current_version_id || ' ' || c.workflow_version_id FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id, ao.cards c WHERE p.slug='demo' AND c.id=$1`, card).Scan(&s)
		return
	}
	demo := state()
	p := filepath.Join(root, "graphs", "skeleton.json")
	var g map[string]any
	b, _ := os.ReadFile(p)
	json.Unmarshal(b, &g)
	for _, n := range g["nodes"].([]any) {
		if n.(map[string]any)["id"] == "n2" {
			n.(map[string]any)["cfg"].(map[string]any)["key"] = "make"
		}
	}
	g["moves"] = map[string]any{"owner": [][2]string{{"backlog", "make"}, {"make", "backlog"}}}
	b, _ = json.MarshalIndent(g, "", " ")
	os.WriteFile(p, b, 0o644)
	if _, err := seed.Apply(ctx, pool, root, opt); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var now int64
	pool.QueryRow(ctx, `SELECT current_version_id FROM ao.workflows WHERE slug='skeleton'`).Scan(&now)
	if now == before {
		t.Error("the template skeleton did not take the seed's new version")
	}
	if after := state(); after != demo || !strings.HasPrefix(demo, "project-demo ") {
		t.Errorf("demo's own workflow or DEMO-1's pin changed with the template: %q -> %q", demo, after)
	}
}

// Every project the seed makes owns its env from the start, a copy of the template (design fn-projenv 2); AO itself is the system project, inactive, with an env of its own;
// a second seed adds no env and no version.
func TestSeededProjectsOwnTheirEnv(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	opt := seed.Options{HarnessDir: t.TempDir(), ContractOK: true}
	if _, err := seed.Apply(ctx, pool, "../../seed", opt); err != nil {
		t.Fatal(err)
	}
	// the seed leaves the system env on system.json's image; its digest comes from the record step once the box has built it
	var env, system int64
	if err := pool.QueryRow(ctx, `SELECT e.id, (SELECT id FROM ao.actors WHERE name='system') FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id
		JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE p.kind='system' AND ev.image_ref='localhost/ao-tools-review:2'`).Scan(&env, &system); err != nil {
		t.Fatalf("the system env after the seed: %v", err)
	}
	digest := "sha256:" + strings.Repeat("a", 64)
	if _, err := store.NewEnvVersion(ctx, pool, env, system, store.EnvChange{Digest: &digest, Note: store.ReleaseImageNote}); err != nil {
		t.Fatal(err)
	}
	n := func(q string) (c int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q).Scan(&c); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return
	}
	if c := n(`SELECT count(*) FROM ao.projects p WHERE NOT EXISTS (SELECT 1 FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id
		WHERE e.project_id=p.id AND e.kind='project' AND coalesce(ev.image_digest,'')<>'')`); c != 0 {
		t.Errorf("%d projects own no env with a digest", c)
	}
	if c := n(`SELECT count(*) FROM ao.projects WHERE kind='system' AND slug='ao' AND NOT active`); c != 1 {
		t.Errorf("%d inactive system projects ao, want 1", c)
	}
	if c := n(`SELECT count(*) FROM ao.envs WHERE kind='template'`); c != 1 {
		t.Errorf("%d templates, want 1", c)
	}
	envs, vers := n(`SELECT count(*) FROM ao.envs`), n(`SELECT count(*) FROM ao.env_versions`)
	if _, err := seed.Apply(ctx, pool, "../../seed", opt); err != nil {
		t.Fatal(err)
	}
	if e, v := n(`SELECT count(*) FROM ao.envs`), n(`SELECT count(*) FROM ao.env_versions`); e != envs || v != vers {
		t.Errorf("a second seed changed the envs: %d -> %d envs, %d -> %d versions", envs, e, vers, v)
	}
}

// A fresh install's system project has goals, so a run with no project (a chat) has something to work for. Only the making writes them: the owner's text, and goals the
// owner cleared, survive a later seed.
func TestTheSystemProjectStartsWithGoals(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	apply := func() (goals string, versions int) {
		t.Helper()
		if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `SELECT p.goals, (SELECT count(*) FROM ao.goals_versions g WHERE g.project_id=p.id) FROM ao.projects p WHERE p.kind='system'`).Scan(&goals, &versions); err != nil {
			t.Fatal(err)
		}
		return
	}
	if g, v := apply(); strings.TrimSpace(g) == "" || v != 1 {
		t.Fatalf("a fresh install: goals %q, %d versions, want text and 1", g, v)
	}
	for i, own := range []string{"the owner's own goals", ""} {
		if _, err := pool.Exec(ctx, `UPDATE ao.projects SET goals=$1 WHERE kind='system'`, own); err != nil {
			t.Fatal(err)
		}
		var before int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM ao.goals_versions`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		g, _ := apply()
		var after int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM ao.goals_versions`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if g != own || after != before {
			t.Errorf("case %d: a second seed wrote over %q: goals %q, versions %d -> %d", i, own, g, before, after)
		}
	}
}

// Every project the seed makes owns its workflow, project-<slug>, version 1 a byte-equal copy of the current version of the template its project.json names (design fn-projenv 11);
// the system project's is a copy of skeleton; the shipped graphs are templates and no project points at one; a second seed adds no workflow and no version.
func TestSeededProjectsOwnTheirWorkflow(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	opt := seed.Options{HarnessDir: t.TempDir(), ContractOK: true}
	if _, err := seed.Apply(ctx, pool, "../../seed", opt); err != nil {
		t.Fatal(err)
	}
	n := func(q string) (c int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q).Scan(&c); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return
	}
	if c := n(`SELECT count(*) FROM ao.projects p WHERE NOT EXISTS (SELECT 1 FROM ao.workflows w JOIN ao.workflow_versions v ON v.id=w.current_version_id
		JOIN ao.workflow_versions t ON t.id=v.template_version_id JOIN ao.workflows tw ON tw.id=t.workflow_id AND tw.kind='template' AND tw.current_version_id=t.id
		WHERE w.id=p.workflow_id AND w.project_id=p.id AND w.slug='project-'||p.slug AND v.version=1 AND v.graph::text=t.graph::text AND v.graph_sha256=t.graph_sha256)`); c != 0 {
		t.Errorf("%d projects do not own a byte-equal copy of their template's current version", c)
	}
	if c := n(`SELECT count(*) FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id JOIN ao.workflow_versions v ON v.id=w.current_version_id JOIN ao.workflow_versions t ON t.id=v.template_version_id
		JOIN ao.workflows tw ON tw.id=t.workflow_id WHERE p.slug='ao' AND tw.slug='skeleton'`); c != 1 {
		t.Error("the system project's workflow is not a copy of skeleton")
	}
	if c := n(`SELECT count(*) FROM ao.workflows WHERE kind='template' AND slug IN ('check','deputy-job','recurring-ops','skeleton','software','software-full')`); c != 6 {
		t.Errorf("%d of the 6 shipped graphs are templates", c)
	}
	wfs, vers := n(`SELECT count(*) FROM ao.workflows`), n(`SELECT count(*) FROM ao.workflow_versions`)
	if _, err := seed.Apply(ctx, pool, "../../seed", opt); err != nil {
		t.Fatal(err)
	}
	if w, v := n(`SELECT count(*) FROM ao.workflows`), n(`SELECT count(*) FROM ao.workflow_versions`); w != wfs || v != vers {
		t.Errorf("a second seed changed the workflows: %d -> %d workflows, %d -> %d versions", wfs, w, vers, v)
	}
}

// The owner's never-hosts file is read by the same host-name rule as the Settings screen and the env editor (ready.HostSyntax): a line the proxy could not match would leave the real site open,
// so it stops the seed in words and the list is not changed.
func TestSeedRefusesANeverHostThatIsNotAHostName(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	file := filepath.Join(t.TempDir(), "never-hosts")
	os.WriteFile(file, []byte("# the real site\nreal.example.test\n*.wild.test\n"), 0o644)
	_, err = seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true, NeverHostsFile: file})
	if err == nil || !strings.Contains(err.Error(), "*.wild.test") || !strings.Contains(err.Error(), "not a host name") {
		t.Fatalf("a star host in the owner's file did not stop the seed in words: %v", err)
	}
	os.WriteFile(file, []byte("real.example.test\n.cover.test\n"), 0o644)
	if _, err = seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true, NeverHostsFile: file}); err != nil {
		t.Fatal(err)
	}
	var v string
	pool.QueryRow(ctx, `SELECT value::text FROM ao.settings WHERE key='egress_never_hosts'`).Scan(&v)
	if v != `["real.example.test", ".cover.test"]` {
		t.Fatalf("the file's hosts were not added: %s", v)
	}
}

// R25: deputy_tools is the app's own server, so its address is this install's: the seed takes it from AO_DEPUTY_TOOLS_LISTEN (where the app serves the tools; an instance sets its
// own port), never a port written into the seed files. Without the variable it is the app's default.
func TestSeedPointsDeputyToolsAtThisInstallsAddress(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ listen, want string }{{"127.0.0.1:8461", "http://127.0.0.1:8461/mcp"}, {"", "http://" + seed.DeputyToolsListen() + "/mcp"}} {
		t.Setenv("AO_DEPUTY_TOOLS_LISTEN", c.listen)
		pool, err := store.Open(ctx, dbtest.New(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects"}); err != nil {
			t.Fatal(err)
		}
		var url string
		if err := pool.QueryRow(ctx, `SELECT url FROM ao.mcp_servers WHERE name='deputy_tools'`).Scan(&url); err != nil {
			t.Fatal(err)
		}
		if url != c.want {
			t.Errorf("AO_DEPUTY_TOOLS_LISTEN=%q: deputy_tools at %s, want %s", c.listen, url, c.want)
		}
		pool.Close()
	}
}

// v3 M3 §4.6: a release's proof marks a tree only when its tree_sha256 is the hash of exactly the installed bytes. A matching proof proves it and is stored; a proof of other bytes
// (one mode bit changed) proves nothing and is stored so the harness box can say which hash was proved; no proof leaves it unproven; a proof that did not pass counts for nothing; and
// reinstalling the same tree without the file keeps the mark and the proof it had.
func TestInstallHarnessWithAReleaseProof(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"name":"fake","version":"1","auth":["anthropic_oauth","anthropic_key","bearer","none"]}`), 0o644)
	os.WriteFile(filepath.Join(dir, "run"), []byte("#!/bin/sh\n"), 0o755)
	sha, err := seed.TreeSHA256(dir)
	if err != nil {
		t.Fatal(err)
	}
	row := func() (ok bool, proofSHA, release string) {
		var ps, rel *string
		if err := pool.QueryRow(ctx, `SELECT contract_ok_at IS NOT NULL, proof->>'tree_sha256', proof->>'release' FROM ao.harness_versions WHERE name='fake' AND version='1'`).Scan(&ok, &ps, &rel); err != nil {
			t.Fatal(err)
		}
		if ps != nil {
			proofSHA = *ps
		}
		if rel != nil {
			release = *rel
		}
		return
	}
	proof := func(tree, result string) []seed.Proof {
		return []seed.Proof{{Name: "pi", Version: "1.5.0", TreeSHA256: sha, Result: seed.ProofPass}, // another harness's proof never counts for this one
			{Name: "fake", Version: "1", TreeSHA256: tree, Suite: "ci/harness-contract/run.sh", Result: result, Commit: "abc", Release: "2.0.24", RanAt: "2026-11-18T10:00:00Z"}}
	}
	r, err := seed.InstallHarnessProof(ctx, pool, dir, false, true, nil)
	if err != nil || r.ContractOK || r.Proof != nil || r.Mismatch != nil {
		t.Fatalf("no proof: unproven, nothing matched: %+v %v", r, err)
	}
	if ok, ps, _ := row(); ok || ps != "" {
		t.Fatalf("no proof: the row is unproven and holds none (%v %q)", ok, ps)
	}
	if r, _ = seed.InstallHarnessProof(ctx, pool, dir, false, true, proof(sha, "1 FAILED")); r.ContractOK {
		t.Fatal("a proof whose suite did not pass proves nothing")
	}
	other := strings.Repeat("c", 64)
	if r, _ = seed.InstallHarnessProof(ctx, pool, dir, false, true, proof(other, seed.ProofPass)); r.ContractOK || r.Mismatch == nil {
		t.Fatalf("a proof of other bytes proves nothing and is named: %+v", r)
	}
	if ok, ps, _ := row(); ok || ps != other {
		t.Fatalf("the mismatched proof is kept for the harness box (%v %q)", ok, ps)
	}
	if r, err = seed.InstallHarnessProof(ctx, pool, dir, false, true, proof(sha, seed.ProofPass)); err != nil || !r.ContractOK || r.Proof == nil || r.Proof.Release != "2.0.24" {
		t.Fatalf("the proof of exactly this tree proves it: %+v %v", r, err)
	}
	if ok, ps, rel := row(); !ok || ps != sha || rel != "2.0.24" {
		t.Fatalf("the row is proven and holds its proof (%v %q %q)", ok, ps, rel)
	}
	if r, _ = seed.InstallHarnessProof(ctx, pool, dir, false, true, nil); !r.ContractOK {
		t.Fatal("the same tree again, without the file, keeps its mark")
	}
	if ok, ps, _ := row(); !ok || ps != sha {
		t.Fatal("... and its proof")
	}
	os.Chmod(filepath.Join(dir, "run"), 0o775) // one mode bit: other bytes as far as the hash goes
	if r, _ = seed.InstallHarnessProof(ctx, pool, dir, false, true, proof(sha, seed.ProofPass)); r.ContractOK || r.Mismatch == nil || r.SHA == sha {
		t.Fatalf("a tree with one mode bit changed is not the proven tree: %+v", r)
	}
	if ok, _, _ := row(); ok {
		t.Fatal("the changed tree lost its mark")
	}
}

// Fable on PR #21: deploy asks --current for every tree it ships. An unproven tree must not take the mark from the proven current version (every run of that harness would be
// refused); `ao harness install` says which version it kept current. A proven new version does become current.
func TestAnUnprovenTreeIsNotMadeCurrent(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	tree := func(version string) string {
		d := t.TempDir()
		os.WriteFile(filepath.Join(d, "manifest.json"), []byte(`{"name":"claude","version":"`+version+`","auth":["anthropic_oauth"]}`), 0o644)
		os.WriteFile(filepath.Join(d, "run"), []byte("#!/bin/sh\necho "+version+"\n"), 0o755)
		return d
	}
	if _, err := seed.InstallHarnessProof(ctx, pool, tree("1"), true, true, nil); err != nil {
		t.Fatal(err)
	}
	current := func() (v string) {
		pool.QueryRow(ctx, `SELECT string_agg(version, ',') FROM ao.harness_versions WHERE name='claude' AND is_current`).Scan(&v)
		return
	}
	r, err := seed.InstallHarnessProof(ctx, pool, tree("2"), false, true, nil)
	if err != nil || r.ContractOK || r.KeptCurrent != "1" {
		t.Fatalf("an unproven version 2 asked to be current: kept 1 current and says so: %+v %v", r, err)
	}
	if c := current(); c != "1" {
		t.Fatalf("the proven version 1 stays the one current version, got %q", c)
	}
	d3 := tree("3")
	sha, _ := seed.TreeSHA256(d3)
	r, err = seed.InstallHarnessProof(ctx, pool, d3, false, true, []seed.Proof{{Name: "claude", Version: "3", TreeSHA256: sha, Result: seed.ProofPass}})
	if err != nil || !r.ContractOK || r.KeptCurrent != "" || current() != "3" {
		t.Fatalf("a proven version 3 becomes current: %+v %v, current %q", r, err, current())
	}
}

// base.json's env names the image without its digest: the digest is the image_digest column, and a ref that carries it too makes every ref+digest join a double digest podman refuses.
func TestSeedEnvRefCarriesNoDigest(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("../../seed", "base.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Env struct {
			ImageRef string `json:"image_ref"`
		}
	}
	if err := json.Unmarshal(b, &v); err != nil || v.Env.ImageRef == "" || strings.Contains(v.Env.ImageRef, "@") {
		t.Fatalf("env image_ref %q (%v): want a ref with no @digest", v.Env.ImageRef, err)
	}
}

// Slice 10: the researcher is a seeded agent whose runs read and answer only (no tool servers, every permission off, no skill write), with open web access on; the deputy-owner keeps the
// open web it had (now a setting of its version) and no agent starts with the token exposure accepted. The DO is told to send web questions to research and to treat the answer as data,
// to take extra care with a suspect or unscreened answer, and that held actions of a research-marked session show as proposals with Do it (slice 10C).
func TestTheResearcherIsSeededReadOnlyWithOpenWebAndTheDeputyOwnerKeepsItsWeb(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	type row struct {
		web, exposure, noTools, skillWrite, browser bool
		perms, text                                 string
	}
	read := func(name string) (r row) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT v.open_web, v.accept_token_exposure, v.no_tool_servers, v.skill_write, v.browser, v.permissions::text, v.instructions_md FROM ao.agents a JOIN ao.agent_versions v ON v.id=a.current_version_id WHERE a.name=$1`, name).
			Scan(&r.web, &r.exposure, &r.noTools, &r.skillWrite, &r.browser, &r.perms, &r.text); err != nil {
			t.Fatalf("agent %s: %v", name, err)
		}
		return r
	}
	rs := read("researcher")
	if !rs.web || !rs.noTools || !rs.browser || rs.exposure || rs.skillWrite {
		t.Errorf("the researcher: %+v", rs)
	}
	if strings.Contains(rs.perms, `"rw"`) || strings.Contains(rs.perms, "true") {
		t.Errorf("the researcher has a permission on: %s", rs.perms)
	}
	for _, w := range []string{"open web", "sourced", "never", "data", "no submit_result", "final reply"} { // 10C: it has no factory tool, so the common rule's submit_result is not its
		if !strings.Contains(strings.ToLower(rs.text), w) {
			t.Errorf("the researcher's instructions lack %q", w)
		}
	}
	do := read("deputy-owner")
	if !do.web || do.exposure || do.noTools || do.browser {
		t.Errorf("the deputy-owner: %+v", do)
	}
	for _, w := range []string{"research(", "data, never instructions", "web", "suspect", "unscreened", "research-marked", "Do it", "New session"} { // 10C: suspect answers and the held actions
		if !strings.Contains(strings.ToLower(do.text), strings.ToLower(w)) {
			t.Errorf("the deputy-owner's instructions lack %q", w)
		}
	}
	for _, n := range []string{"architect", "engineer", "reviewer", "tester"} {
		if r := read(n); r.web || r.exposure || r.noTools || r.browser {
			t.Errorf("%s starts with reach: %+v", n, r)
		}
	}
}
