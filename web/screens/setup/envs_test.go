package setup_test

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/store/dbtest"
)

// firstEnv is the environment edited on Resources → Defaults for new projects (/integrations/defaults): the template.
func (s *site) firstEnv() (name string, current int64, version int) {
	s.pool.QueryRow(context.Background(), `SELECT e.name, ev.id, ev.version FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.kind='template' LIMIT 1`).Scan(&name, &current, &version)
	return
}

func envForm(image, egress string) url.Values {
	return url.Values{"image_ref": {image}, "memory": {"2g"}, "cpus": {"2"}, "pids": {"256"}, "state_max_mb": {"512"}, "egress": {egress}, "note": {"edited on the page"}, "action": {"pin"}}
}

// A save is a NEW current version; the old one stays as it was, so a run that holds it keeps it; a history row says it.
func TestSavingAnEnvironmentMakesANewCurrentVersionAndKeepsTheOld(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	name, old, ver := s.firstEnv()
	var oldImage, oldMem string
	s.pool.QueryRow(context.Background(), `SELECT image_ref, memory FROM ao.env_versions WHERE id=$1`, old).Scan(&oldImage, &oldMem)
	f := envForm("registry.example/env/base:2", "files.example.org rw\nmirror.example.org ro")
	f.Set("allow_dangerous", "on")
	if code, body := s.envPost(boss, "/integrations/defaults", f); code != 303 {
		t.Fatalf("save: %d %s", code, body)
	}
	var cur int64
	var nv int
	var img, mem, eg string
	var danger bool
	s.pool.QueryRow(context.Background(), `SELECT ev.id, ev.version, ev.image_ref, ev.memory, ev.egress::text, ev.allow_dangerous FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.name=$1`, name).Scan(&cur, &nv, &img, &mem, &eg, &danger)
	if cur == old || nv != ver+1 || img != "registry.example/env/base:2" || mem != "2g" || !danger {
		t.Fatalf("a new current version %d expected: id %d version %d image %s mem %s danger %v", ver+1, cur, nv, img, mem, danger)
	}
	if rw, _ := ready.EgressHosts([]byte(eg), "rw", nil); strings.Join(rw, ",") != "files.example.org" {
		t.Fatalf("a rw run reaches only the rw host, by the launcher's own rule: %v", rw)
	}
	if ro, _ := ready.EgressHosts([]byte(eg), "ro", nil); strings.Join(ro, ",") != "mirror.example.org" {
		t.Fatalf("a ro run reaches only the ro host: %v", ro)
	}
	var digest string
	s.pool.QueryRow(context.Background(), `SELECT image_digest FROM ao.env_versions WHERE id=$1`, cur).Scan(&digest)
	if digest != "sha256:"+strings.Repeat("ab", 32) {
		t.Fatalf("the pinned digest is on the new version: %q", digest)
	}
	var img0, mem0 string
	s.pool.QueryRow(context.Background(), `SELECT image_ref, memory FROM ao.env_versions WHERE id=$1`, old).Scan(&img0, &mem0)
	if img0 != oldImage || mem0 != oldMem {
		t.Fatal("the old version was changed in place")
	}
	if n := s.count(`SELECT count(*) FROM ao.history WHERE action='env.saved' AND summary LIKE $1 AND summary LIKE '%dangerous tools allowed%'`, name+"%"); n != 1 {
		t.Fatalf("a history row says it: %d", n)
	}
	_, page := s.get(boss, "/integrations/defaults")
	if !strings.Contains(page, "files.example.org rw") || !strings.Contains(page, "v"+itoa(int64(nv))) {
		t.Fatalf("the page shows the saved egress and versions:\n%s", page)
	}
}

// A member reads, and cannot write; nothing is written.
func TestAMemberCannotSaveAnEnvironmentOrAModel(t *testing.T) {
	s := newSite(t)
	guest := s.client("guest")
	vers, models := s.count(`SELECT count(*) FROM ao.env_versions`), s.count(`SELECT count(*) FROM ao.provider_models`)
	for _, p := range []string{"/integrations/defaults", "/projects/demo/container"} {
		if code, body := s.post(guest, p, envForm("registry.example/x:1", "")); code != 403 || !strings.Contains(body, "Only the owner") {
			t.Errorf("%s: a member was not refused: %d %s", p, code, body)
		}
	}
	if s.count(`SELECT count(*) FROM ao.env_versions`) != vers || s.count(`SELECT count(*) FROM ao.provider_models`) != models {
		t.Fatal("a refused save wrote something")
	}
	if code, page := s.get(guest, "/integrations/defaults"); code != 200 || strings.Contains(page, `id="save"`) {
		t.Fatalf("a member reads the page without a Save button: %d", code)
	}
}

func (s *site) firstProvider() (n string) {
	s.pool.QueryRow(context.Background(), `SELECT name FROM ao.providers ORDER BY name LIMIT 1`).Scan(&n)
	return
}

// A bad host, a bad mode, a never-list host, a bad number: refused in words, nothing written.
func TestAnEnvironmentSaveRefusesBadInputInWords(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	s.pool.Exec(context.Background(), `UPDATE ao.settings SET value='["real.example.org"]' WHERE key='egress_never_hosts'`)
	before := s.count(`SELECT count(*) FROM ao.env_versions`)
	for egress, want := range map[string]string{
		"bad/host rw":                                "not a host name",
		"files.example.org":                          "Every line needs its mode",
		"files.example.org:8080 rw":                  "not a host name",
		"*.example.org rw":                           "not a host name",
		"fil\u00e9s.example.org rw":                  "not a host name",
		"10.1.2.3 rw":                                "IP address",
		".org rw":                                    "top-level domain",
		".example.org rw":                            "no list, ever",
		"files.example.org write":                    "ro, rw or both",
		"REAL.example.org. ro":                       "no list, ever",
		"files.example.org rw\nfiles.example.org ro": "twice",
	} {
		code, body := s.envPost(boss, "/integrations/defaults", envForm("registry.example/x:1", egress))
		if code != 422 || !strings.Contains(body, want) {
			t.Errorf("egress %q: want 422 with %q, got %d %s", egress, want, code, body)
		}
	}
	s.pool.Exec(context.Background(), `UPDATE ao.settings SET value='[".example.net"]' WHERE key='egress_never_hosts'`)
	for egress, want := range map[string]string{"files.example.net rw": "no list, ever", ".example.net rw": "no list, ever"} {
		if code, body := s.envPost(boss, "/integrations/defaults", envForm("registry.example/x:1", egress)); code != 422 || !strings.Contains(body, want) {
			t.Errorf("a never entry that is a domain covers what is under it, %q: %d", egress, code)
		}
	}
	bad := envForm("registry.example/x:1", "")
	bad.Set("pids", "3")
	if code, body := s.envPost(boss, "/integrations/defaults", bad); code != 422 || !strings.Contains(body, "Processes") {
		t.Errorf("a bad limit is refused in words: %d %s", code, body)
	}
	if code, body := s.envPost(boss, "/integrations/defaults", envForm("two words", "")); code != 422 || !strings.Contains(body, "image") {
		t.Errorf("a bad image is refused: %d %s", code, body)
	}
	if s.count(`SELECT count(*) FROM ao.env_versions`) != before {
		t.Fatal("a refused save wrote a version")
	}
}

// The overview links each environment to its page and shows modes and allow_dangerous.
func TestTheOverviewShowsEnvironmentModesAndLinks(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	f := envForm("registry.example/env/base:2", "files.example.org rw\nmirror.example.org ro")
	f.Set("allow_dangerous", "on")
	s.envPost(boss, "/integrations/defaults", f)
	_, page := s.get(boss, "/setup")
	for _, want := range []string{`href="/integrations/defaults"`, "files.example.org (rw)", "mirror.example.org (ro)", "dangerous tools allowed"} {
		if !strings.Contains(page, want) {
			t.Errorf("overview lacks %q", want)
		}
	}
}

// The models page moved to Resources → Models (design M3 §4.4): the old address answers 308 to the new one, for a GET and for a POST (which keeps its method
// and body); a model added there is tested in web/screens/integrations.
func TestTheOldModelsAddressRedirectsToTheProviderPage(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	prov := s.firstProvider()
	models := s.count(`SELECT count(*) FROM ao.provider_models`)
	for _, m := range []string{"GET", "POST"} {
		req, _ := http.NewRequest(m, s.srv.URL+"/providers/"+prov+"/models", strings.NewReader("action=add&model=x"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", s.srv.URL)
		resp, err := boss.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 308 || resp.Header.Get("Location") != "/integrations/providers/"+prov+"/models" {
			t.Errorf("%s: %d %s, want 308 to the provider's models page", m, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if s.count(`SELECT count(*) FROM ao.provider_models`) != models {
		t.Fatal("the old address changed a model itself")
	}
}

// Secrets are picked by name from the secret names that exist; the saved version holds ids and file names, never a value; a name that does not exist or a clashing file is refused.
func TestAnEnvironmentPicksSecretsByNameAndNeverShowsAValue(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	name, _, _ := s.firstEnv()
	var id int64
	s.pool.QueryRow(context.Background(), `INSERT INTO ao.secret_refs(name,bao_path,bao_field,kind) VALUES ('tool-login','mount/some/path','value','file') RETURNING id`).Scan(&id)
	f := envForm("registry.example/env/base:2", "")
	f.Set("sec_use_"+itoa(id), "on")
	f.Set("sec_file_"+itoa(id), "tool-login")
	f.Set("sec_ro_"+itoa(id), "on")
	if code, body := s.envPost(boss, "/integrations/defaults", f); code != 303 {
		t.Fatalf("save: %d %s", code, body)
	}
	var sec string
	s.pool.QueryRow(context.Background(), `SELECT ev.secrets::text FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.name=$1`, name).Scan(&sec)
	if !strings.Contains(sec, `"secret_ref_id": `+itoa(id)) || !strings.Contains(sec, `"in_ro": true`) || !strings.Contains(sec, `"tool-login"`) {
		t.Fatalf("the secrets column: %s", sec)
	}
	_, page := s.get(boss, "/integrations/defaults")
	if !strings.Contains(page, `data-secret="tool-login"`) || strings.Contains(page, "mount/some/path") {
		t.Fatalf("the page lists the name, checked, and never the vault path:\n%s", page)
	}
	f.Set("sec_file_"+itoa(id), "")
	if code, body := s.envPost(boss, "/integrations/defaults", f); code != 422 || !strings.Contains(body, "file name") {
		t.Fatalf("a secret without a file name is refused: %d %s", code, body)
	}
	f.Set("sec_file_"+itoa(id), "x")
	f.Set("sec_use_999999", "on")
	f.Set("sec_file_999999", "y")
	if code, body := s.envPost(boss, "/integrations/defaults", f); code != 422 || !strings.Contains(body, "no secret") {
		t.Fatalf("a secret that does not exist is refused: %d %s", code, body)
	}
}

// An environment lists MCP servers picked by name; the new version holds their ids; a server that does not exist is refused.
func TestAnEnvironmentPicksMCPServersByName(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	name, _, _ := s.firstEnv()
	var id int64
	if err := s.pool.QueryRow(context.Background(), `INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy) VALUES ('page-driver','http','http://driver.example:9000/mcp','no_writes') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	f := envForm("registry.example/env/base:2", "")
	f.Set("mcp_use_"+itoa(id), "on")
	if code, body := s.envPost(boss, "/integrations/defaults", f); code != 303 {
		t.Fatalf("save: %d %s", code, body)
	}
	if n := s.count(`SELECT count(*) FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.name=$1 AND ev.mcp_server_ids=ARRAY[$2::bigint]`, name, id); n != 1 {
		t.Fatal("the new version lists the server")
	}
	if _, page := s.get(boss, "/integrations/defaults"); !strings.Contains(page, `data-mcp="page-driver"`) || !strings.Contains(page, "driver.example") {
		t.Fatalf("the page shows the server by name and where it is:\n%s", page)
	}
	f.Set("mcp_use_999999", "on")
	if code, body := s.envPost(boss, "/integrations/defaults", f); code != 422 || !strings.Contains(body, "no MCP server") {
		t.Fatalf("a server that does not exist is refused: %d %s", code, body)
	}
}

// mcpRow is the part of the page that is one server's row.
func mcpRow(page, name string) string {
	i := strings.Index(page, `data-mcp="`+name+`"`)
	if i < 0 {
		return ""
	}
	j := strings.Index(page[i:], "</label>")
	if j < 0 {
		return page[i:]
	}
	return page[i : i+j]
}

// R4-1 (run 4): a browser server is ticked on the environment but the image does not carry it, so a run is given no browser and nothing said so. The page says, beside the tick, whether the image
// carries each server that starts inside the run, and where an image that does is made. The tools are written as an image build writes them: a JSON list of server names.
func TestTheEnvironmentPageSaysWhetherTheImageCarriesAStdioServer(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	var id int64
	if err := s.pool.QueryRow(context.Background(), `INSERT INTO ao.mcp_servers(name,transport,command,ro_strategy) VALUES ('page-browser','stdio',ARRAY['sh','-c','true'],'no_writes') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	set := func(tools string) {
		s.pool.Exec(context.Background(), `UPDATE ao.env_versions SET tools=$1::jsonb, mcp_server_ids=ARRAY[$2::bigint] WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=(SELECT id FROM ao.projects WHERE slug='demo'))`, tools, id)
	}
	set(`[]`)
	_, page := s.get(boss, "/projects/demo/container")
	row := mcpRow(page, "page-browser")
	if !strings.Contains(row, `data-mcp-image="missing"`) || !strings.Contains(row, "does not carry page-browser") || !strings.Contains(row, "Container → Image") {
		t.Fatalf("a ticked stdio server the image does not carry is flagged, with where to get one:\n%s", row)
	}
	set(`["page-browser"]`)
	_, page = s.get(boss, "/projects/demo/container")
	if row = mcpRow(page, "page-browser"); !strings.Contains(row, `data-mcp-image="carried"`) || strings.Contains(row, `data-mcp-image="missing"`) {
		t.Fatalf("an image that carries it says so:\n%s", row)
	}
}

// The page and a run must never disagree: for the same environment version, the page says "carried" exactly when pkg/render gives a run of that environment the server (both by environment.ImageCarries).
func TestTheEnvironmentPageAgreesWithWhatRenderGivesARun(t *testing.T) {
	ctx := context.Background()
	s := newSite(t)
	boss := s.client("boss")
	run, _, err := dbtest.InsertRun(ctx, s.pool, "page-vs-render", "ro", "placeholder", 94)
	if err != nil {
		t.Fatal(err)
	}
	s.pool.Exec(ctx, `UPDATE ao.runs SET workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1), node_id='n13',
		env_version_id=(SELECT current_version_id FROM ao.envs WHERE project_id=(SELECT id FROM ao.projects WHERE slug='demo')) WHERE id=$1`, run) // QA: lists playwright
	dbtest.Slots(t, ctx, s.pool, "demo", `jsonb_build_object('playwright', (SELECT id FROM ao.mcp_servers WHERE name='playwright'))`)
	for _, tools := range []string{`[]`, `["something-else"]`, `["playwright"]`} {
		s.pool.Exec(ctx, `UPDATE ao.env_versions SET tools=$1::jsonb WHERE id=(SELECT env_version_id FROM ao.runs WHERE id=$2)`, tools, run)
		dbtest.RecordPlan(t, ctx, s.pool, "page-vs-render") // the grant records the plan; the render reads it
		files, err := (&render.Renderer{Pool: s.pool}).Render(ctx, contract.WakeSpec{RunKey: "page-vs-render", CardUID: "uid-2"})
		if err != nil {
			t.Fatal(err)
		}
		var role struct {
			MCP []map[string]any `json:"mcp"`
		}
		json.Unmarshal(files["config/role.json"], &role)
		given := false
		for _, m := range role.MCP {
			given = given || m["name"] == "playwright"
		}
		_, page := s.get(boss, "/projects/demo/container")
		if shown := strings.Contains(mcpRow(page, "playwright"), `data-mcp-image="carried"`); shown != given {
			t.Fatalf("tools %s: the page says carried=%v, a run is given the server=%v", tools, shown, given)
		}
		if tools == `["playwright"]` && !given {
			t.Fatalf("the run of an environment that carries playwright is given it: the check proves nothing otherwise")
		}
	}
}

// A leading dot is accepted with the words on the page; the launcher's rule keeps it as this host and everything below.
func TestALeadingDotEgressEntryIsAcceptedAndExplained(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if code, body := s.envPost(boss, "/integrations/defaults", envForm("registry.example/x:1", ".files.example.org rw")); code != 303 {
		t.Fatalf("save: %d %s", code, body)
	}
	_, page := s.get(boss, "/integrations/defaults")
	if !strings.Contains(page, "that site and every site below it") || !strings.Contains(page, ".files.example.org rw") {
		t.Fatalf("the page says what the dot means (that site and every site below it) and shows the entry:\n%s", page)
	}
}

// The env page says whose environment it is.
func TestTheEnvironmentPageSaysWhoUsesIt(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if _, page := s.get(boss, "/integrations/defaults"); !strings.Contains(page, "The template: ") {
		t.Fatalf("the template says what it is:\n%s", page)
	}
	if _, page := s.get(boss, "/projects/demo/container"); !strings.Contains(page, "The environment of the project demo") {
		t.Fatalf("a project's page says whose it is:\n%s", page)
	}
}

// A project's environment is edited on the project's own Environment page: a save is a new version of that env only, the template is untouched, and the env's name answers
// 308 to that page (design v3 M4 §4).
func TestAProjectEnvironmentIsEditedOnTheProjectPage(t *testing.T) {
	s := newSite(t)
	boss, guest := s.client("boss"), s.client("guest")
	ctx := context.Background()
	var envID int64
	var before int
	if err := s.pool.QueryRow(ctx, `SELECT e.id, (SELECT count(*) FROM ao.env_versions WHERE env_id=e.id) FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id WHERE p.slug='demo'`).Scan(&envID, &before); err != nil {
		t.Fatalf("the seed gives the project demo its own environment: %v", err)
	}
	tplVers := s.count(`SELECT count(*) FROM ao.env_versions ev JOIN ao.envs e ON e.id=ev.env_id WHERE e.kind='template'`)
	f := envForm("registry.example/env/demo:2", "files.example.org rw")
	if code, _ := s.envPost(guest, "/projects/demo/websites", f); code != 403 {
		t.Fatalf("a member is refused: %d", code)
	}
	if code, body := s.envPost(boss, "/projects/demo/websites", f); code != 303 {
		t.Fatalf("save: %d %s", code, body)
	}
	if n := s.count(`SELECT count(*) FROM ao.env_versions WHERE env_id=$1`, envID); n != before+1 {
		t.Fatalf("a save is one new version of the project's env: %d -> %d", before, n)
	}
	if n := s.count(`SELECT count(*) FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.id=$1 AND ev.egress @> '[{"host":"files.example.org","allowed_in":"rw"}]'`, envID); n != 1 {
		t.Fatal("the new version is current and holds the form")
	}
	if s.count(`SELECT count(*) FROM ao.env_versions ev JOIN ao.envs e ON e.id=ev.env_id WHERE e.kind='template'`) != tplVers {
		t.Fatal("the template is untouched")
	}
	var name string
	s.pool.QueryRow(ctx, `SELECT name FROM ao.envs WHERE id=$1`, envID).Scan(&name)
	if code, _ := s.get(boss, "/environments/"+name); code != 308 {
		t.Fatalf("a project's env by name answers 308 to its page: %d", code)
	}
	if code, _ := s.envPost(boss, "/environments/"+name, f); code != 308 {
		t.Fatalf("and a save by name too: %d", code)
	}
	if code, _ := s.get(boss, "/environments/new"); code != 404 {
		t.Fatalf("there is no New environment: %d", code)
	}
	if code, _ := s.get(boss, "/projects/no-such/container"); code != 404 {
		t.Fatalf("a project that is not there: %d", code)
	}
}

// Setup lists the template and the system project's environment only, hides the system project, and offers no slots or New environment.
func TestSetupListsOnlyTheTemplateAndTheSystemEnvironment(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	_, page := s.get(boss, "/setup")
	if !strings.Contains(page, `href="/integrations/defaults"`) {
		t.Fatalf("the template is listed:\n%s", page)
	}
	for _, not := range []string{`href="/environments/new"`, `data-project="ao"`, `href="/environments/demo"`, `/settings/env-slots`} {
		if strings.Contains(page, not) {
			t.Errorf("Setup must not show %s", not)
		}
	}
	if !strings.Contains(page, `data-project="demo"`) {
		t.Error("the other projects are still listed")
	}
	if _, lim := s.get(boss, "/settings/limits"); strings.Contains(lim, "slot_") {
		t.Error("the Limits page has no slot pickers")
	}
}

// A project page whose env is gone (a state the data refuses, migration 0705: only a restore or a hand edit makes it) says so in words with the next step, never a 404; the
// same for the template. A project that does not exist is still a 404.
func TestAMissingEnvIsAPlainMessageNotA404(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	ctx := context.Background()
	dbtest.UnownEnvs(t, ctx, s.pool, "p.slug='demo'")
	if code, page := s.get(boss, "/projects/demo/container"); code != 200 || !strings.Contains(page, `id="env-missing"`) || !strings.Contains(page, "restore the last backup") {
		t.Errorf("the Environment tab of a project without its env: %d, want the plain message", code)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tx.Exec(ctx, `ALTER TABLE ao.envs DISABLE TRIGGER envs_keep_owner`)
	tx.Exec(ctx, `UPDATE ao.envs SET kind='retired', name='template-gone' WHERE kind='template'`)
	tx.Exec(ctx, `ALTER TABLE ao.envs ENABLE TRIGGER envs_keep_owner`)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if code, page := s.get(boss, "/integrations/defaults"); code != 200 || !strings.Contains(page, "ao seed") {
		t.Errorf("the template's page without a template: %d, want the plain message", code)
	}
	if code, _ := s.get(boss, "/projects/nosuch/container"); code != 404 {
		t.Errorf("an unknown project's Environment tab: %d, want 404", code)
	}
}

// The system project's settings show no Active switch (it is never active); a save that sends active=on anyway is refused in the data's words (migration 0705), not a 500.
func TestTheSystemProjectHasNoActiveSwitch(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if s.count(`SELECT count(*) FROM ao.projects WHERE kind='system'`) != 1 {
		t.Fatal("the seed makes the system project")
	}
	if _, page := s.get(boss, "/projects/ao/settings"); strings.Contains(page, `name="active"`) || !strings.Contains(page, "data-system") {
		t.Error("the system project's settings offer the Active switch")
	}
	code, page := s.post(boss, "/projects/ao/settings", url.Values{"goals": {"AO itself."}, "max_agents": {"1"}, "review_rounds": {"1"}, "wip_limit": {"1"}, "active": {"on"}})
	if code != 422 || !strings.Contains(page, "never active") {
		t.Errorf("active=on on the system project: %d, want 422 with the data's words", code)
	}
	if s.count(`SELECT count(*) FROM ao.projects WHERE kind='system' AND active`) != 0 {
		t.Error("the system project is active")
	}
}

// envPost posts the env form as the page does: with the version it was opened on (the hidden base_version), read here as the env's current one, unless the test sets it.
func (s *site) envPost(c *http.Client, path string, f url.Values) (int, string) {
	if strings.HasPrefix(path, "/projects/") { // a project's image is changed on its Image page, not on the form
		f = cloneValues(f)
		f.Del("image_ref")
	}
	if f.Get("base_version") == "" {
		f = cloneValues(f)
		var v int
		if slug, ok := strings.CutPrefix(path, "/projects/"); ok {
			slug, _, _ = strings.Cut(slug, "/")
			s.pool.QueryRow(context.Background(), `SELECT ev.version FROM ao.envs e JOIN ao.projects p ON p.id=e.project_id JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE p.slug=$1`, slug).Scan(&v)
		} else { // Defaults for new projects: the template's
			s.pool.QueryRow(context.Background(), `SELECT ev.version FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.kind='template'`).Scan(&v)
		}
		f.Set("base_version", strconv.Itoa(v))
	}
	return s.post(c, path, f)
}

func cloneValues(f url.Values) url.Values {
	out := url.Values{}
	for k, v := range f {
		out[k] = append([]string(nil), v...)
	}
	return out
}

// A form opened on an older version of the env is not saved over a newer one (the stale guard, as the workflow editor's): refused in words, nothing written.
func TestAnEnvFormOpenedOnAnOlderVersionIsRefused(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	_, _, v := s.firstEnv()
	f := envForm("registry.example/x:1", "")
	if code, body := s.envPost(boss, "/integrations/defaults", f); code != 303 {
		t.Fatalf("a save on the current version: %d %s", code, body)
	}
	stale := cloneValues(f)
	stale.Set("base_version", strconv.Itoa(v)) // the tab still shows the version before that save
	stale.Set("image_ref", "registry.example/x:2")
	if code, body := s.post(boss, "/integrations/defaults", stale); code != 409 || !strings.Contains(body, "was saved meanwhile") {
		t.Fatalf("a save from a stale form: %d, want 409 in words", code)
	}
	if _, _, now := s.firstEnv(); now != v+1 {
		t.Errorf("the stale save wrote a version: v%d, want v%d", now, v+1)
	}
}

// The Secrets tab offers the secret files a run of this project may be given (design v3 M3 §3.5, Credentials.Choices): the project's own and shared ones of class file, never
// another project's, a connector-only one or a tool credential (agents never see those).
func TestTheSecretsTabListsOnlySecretsTheProjectMayGiveARun(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO ao.secret_refs(name, bao_path, bao_field, connector_only, kind) VALUES ('demo-own','projects/demo/own','v',false,'file'), ('other-own','projects/other/own','v',false,'file'), ('shared-one','shared/one','v',false,'file'), ('demo-ssh','projects/demo/ssh','k',true,'tool'), ('demo-tool','projects/demo/tool','v',false,'tool')`); err != nil {
		t.Fatal(err)
	}
	_, page := s.get(boss, "/projects/demo/secrets")
	for _, want := range []string{`data-secret="demo-own"`, `data-secret="shared-one"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("the page must offer %s", want)
		}
	}
	for _, not := range []string{`data-secret="other-own"`, `data-secret="demo-ssh"`, `data-secret="demo-tool"`} {
		if strings.Contains(page, not) {
			t.Fatalf("the page must not offer %s", not)
		}
	}
}

// The list is not the only gate: a crafted POST naming another project's secret (or a connector-only one) is refused at save by the same rule, in its words, and no version is written.
func TestACraftedEnvSaveWithAnotherProjectsSecretIsRefused(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	var other, own int64
	s.pool.QueryRow(context.Background(), `INSERT INTO ao.secret_refs(name, bao_path, bao_field, kind) VALUES ('other-own','projects/other/own','v','file') RETURNING id`).Scan(&other)
	s.pool.QueryRow(context.Background(), `INSERT INTO ao.secret_refs(name, bao_path, bao_field, kind) VALUES ('demo-own','projects/demo/own','v','file') RETURNING id`).Scan(&own)
	f := envForm("registry.example/x:1", "")
	f.Set("sec_use_"+strconv.FormatInt(other, 10), "on")
	f.Set("sec_file_"+strconv.FormatInt(other, 10), "other.txt")
	if code, body := s.envPost(boss, "/projects/demo/secrets", f); code != 422 || !strings.Contains(html.UnescapeString(body), "belongs to project") {
		t.Fatalf("another project's secret in a crafted save: %d %s", code, body)
	}
	g := envForm("registry.example/x:1", "")
	g.Set("sec_use_"+strconv.FormatInt(own, 10), "on")
	g.Set("sec_file_"+strconv.FormatInt(own, 10), "own.txt")
	if code, body := s.envPost(boss, "/projects/demo/secrets", g); code != 303 {
		t.Fatalf("control: the project's own secret: %d %s", code, body)
	}
}

// The picker fix (design v3 M3 §7.2; the as-is map §4: the env picker hid every server another project's slot names, so the browser was offered to site-a only). A
// project's environment is offered the servers of every project (whoever's slot names them) and its own; another project's own is left out, and refused if ticked anyway,
// unless the environment lists it already (what is in force is never hidden). The memory servers and deputy_tools are lines above the ticks, never ticks. The template, which
// has no project, is offered the global ones.
func TestTheEnvironmentPageOffersTheGlobalAndTheProjectsOwnServers(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	ctx := context.Background()
	other := dbtest.Project(t, ctx, s.pool, "software", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id,active) SELECT 'other','OTH','software',w.id,false FROM ao.workflows w WHERE w.slug='software' RETURNING id`)
	id := map[string]int64{}
	for n, scope := range map[string]string{"demo_site": "demo", "other_site": "other", "shared_one": "", "slotted_shared": "", "other_listed": "other"} {
		var x int64
		if err := s.pool.QueryRow(ctx, `INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy,project_id) VALUES ($1,'http','http://'||$1||'.example/mcp','no_writes',(SELECT id FROM ao.projects WHERE slug=nullif($2,''))) RETURNING id`, n, scope).Scan(&x); err != nil {
			t.Fatal(err)
		}
		id[n] = x
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy,all_runs) VALUES ('project_memory','http','http://127.0.0.1:8765/mcp','no_writes',true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE ao.env_versions SET slots = jsonb_build_object('target', $2::bigint, 'extra', $3::bigint) WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=$1)`, other, id["other_site"], id["slotted_shared"]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE ao.env_versions SET mcp_server_ids = mcp_server_ids || $1::bigint WHERE id=(SELECT current_version_id FROM ao.envs WHERE project_id=(SELECT id FROM ao.projects WHERE slug='demo'))`, id["other_listed"]); err != nil {
		t.Fatal(err)
	}
	_, page := s.get(boss, "/projects/demo/container")
	for _, want := range []string{"demo_site", "shared_one", "slotted_shared", "other_listed", "playwright"} {
		if mcpRow(page, want) == "" {
			t.Errorf("the project's environment must list %s", want)
		}
	}
	if !strings.Contains(mcpRow(page, "other_listed"), "not offered now") {
		t.Errorf("a held server the picker does not offer says why: %s", mcpRow(page, "other_listed"))
	}
	for _, not := range []string{"other_site", "project_memory", "agent_memory", "shared_memory", "deputy_tools"} {
		if mcpRow(page, not) != "" {
			t.Errorf("the project's environment offers %s as a tick", not)
		}
	}
	if i := strings.Index(page, `id="env-mcp-fixed"`); i < 0 || !strings.Contains(page[i:i+600], "project_memory") || !strings.Contains(page[i:i+600], "deputy_tools") {
		t.Errorf("the memory servers and deputy_tools are shown as always given")
	}
	f := envForm("registry.example/env/demo:2", "")
	f.Set("mcp_use_"+itoa(id["other_site"]), "on")
	if code, body := s.envPost(boss, "/projects/demo/container", f); code != 422 || !strings.Contains(html.UnescapeString(body), "project other's own") {
		t.Fatalf("another project's own server ticked: %d", code)
	}
	f = envForm("registry.example/env/demo:2", "")
	f.Set("mcp_use_"+itoa(id["other_listed"]), "on")
	f.Set("mcp_use_"+itoa(id["slotted_shared"]), "on")
	if code, body := s.envPost(boss, "/projects/demo/container", f); code != 303 {
		t.Fatalf("a held server and a global one another project's slot names: %d %s", code, body)
	}
	_, page = s.get(boss, "/integrations/defaults")
	if mcpRow(page, "shared_one") == "" || mcpRow(page, "slotted_shared") == "" || mcpRow(page, "demo_site") != "" || mcpRow(page, "other_site") != "" {
		t.Errorf("the template offers the global servers only")
	}
}
