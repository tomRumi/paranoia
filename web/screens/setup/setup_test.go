package setup_test

import (
	"agent_orchestrator/web/webtest"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/seed/seedtest"
	envsvc "agent_orchestrator/pkg/service/environment"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/pkg/wfbind"
	"agent_orchestrator/web/core"
	envscreen "agent_orchestrator/web/screens/environment"
	integrationsscreen "agent_orchestrator/web/screens/integrations"
	"agent_orchestrator/web/screens/runs"
	"agent_orchestrator/web/screens/setup"
)

type site struct {
	t       *testing.T
	pool    *pgxpool.Pool
	srv     *httptest.Server
	checked []string // the servers the stand-in broker was asked to check (setup.Deps.CheckServer)
}

// newSite makes a seeded database, two real harness rows with manifests (pi: bearer, claude: anthropic_oauth), two providers, and the app with the Setup and Runs screens.
func newSite(t *testing.T) *site { return newSiteWith(t, nil) }

// newSiteWith is newSite with what a test adds to the Setup pages' dependencies.
func newSiteWith(t *testing.T, more func(*pgxpool.Pool, *setup.Deps)) *site {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	seedtest.Owner(t, pool) // the owner's two providers (the seed brings none)
	for name, auth := range map[string]string{"pi": `["bearer","none"]`, "claude": `["anthropic_oauth","anthropic_key"]`} {
		d := t.TempDir()
		os.WriteFile(filepath.Join(d, "run"), []byte("#!/bin/sh\n"), 0o755)
		os.WriteFile(filepath.Join(d, "manifest.json"), []byte(`{"name":"`+name+`","version":"1","auth":`+auth+`}`), 0o644)
		if _, _, _, err := seed.InstallHarness(ctx, pool, d, true, false); err != nil {
			t.Fatal(err)
		}
	}
	for login, role := range map[string]string{"boss": "owner", "guest": "member"} {
		hash, _ := core.HashPassword("a long enough password")
		var id int64
		pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user',$1) RETURNING id`, login).Scan(&id)
		if _, err := pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,$2,$2,$3,$4)`, id, login, role, hash); err != nil {
			t.Fatal(err)
		}
	}
	srv := core.New(pool, 1)
	st := &site{t: t, pool: pool}
	tools := &svc.ToolServers{UoW: store.UnitOfWork{DB: pool}, Checker: checker{st}, Never: never{pool}}
	integrationsscreen.Register(integrationsscreen.Deps{Core: srv, Credentials: &svc.Credentials{UoW: store.UnitOfWork{DB: pool}}, ToolServers: tools})
	deps := setup.Deps{Core: srv, DB: pool, ToolServers: tools, Catalog: testCatalog}
	if more != nil {
		more(pool, &deps)
	}
	setup.Register(deps)
	// the Environment form, on this database: the env tests post it as the page does
	creds := &svc.Credentials{UoW: store.UnitOfWork{DB: pool}}
	envscreen.Register(envscreen.Deps{Core: srv, Env: &envsvc.Service{UoW: store.UnitOfWork{DB: pool}, Credentials: creds, ToolServers: tools, Pin: func(_ context.Context, image string) (environment.Pin, error) {
		if strings.Contains(image, "missing") {
			return environment.Pin{}, errors.New("podman does not know a digest for " + image)
		}
		return environment.Pin{Ref: image, Digest: "sha256:" + strings.Repeat("ab", 32), Tools: []string{"tool-a"}}, nil
	}}})
	runs.Register(runs.Deps{Core: srv, DB: pool, RunDir: t.TempDir()})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	st.srv = ts
	return st
}

// checker is the broker's check as the Tool servers service sees it: it records the servers it was asked about and offers no tools.
type checker struct{ st *site }

func (c checker) CheckServer(_ context.Context, server, _ string) ([]string, string, string, error) {
	c.st.checked = append(c.st.checked, server)
	return []string{}, "", "", nil
}

// never is the never-list rule on the test database (cmd/ao's neverList).
type never struct{ pool *pgxpool.Pool }

func (n never) NeverHit(ctx context.Context, host string) (string, bool, error) {
	hs, err := ready.NeverHosts(ctx, n.pool)
	if err != nil {
		return "", false, err
	}
	h, bad := ready.NeverHit(host, hs)
	return h, bad, nil
}

func (s *site) client(login string) *http.Client {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := webtest.PostForm(c, s.srv.URL+"/login", url.Values{"login": {login}, "password": {"a long enough password"}})
	if err != nil || resp.StatusCode != 303 {
		s.t.Fatalf("login %s: %v %v", login, resp, err)
	}
	return c
}

func (s *site) post(c *http.Client, path string, v url.Values) (int, string) {
	req, _ := http.NewRequest("POST", s.srv.URL+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (s *site) get(c *http.Client, path string) (int, string) {
	resp, err := c.Get(s.srv.URL + path)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (s *site) count(q string, a ...any) (n int) {
	s.pool.QueryRow(context.Background(), q, a...).Scan(&n)
	return
}

// An edit is a new version: the run that is going keeps the version it started with, the next one uses the new one; the history says who changed what.
func TestAnEditIsANewVersionAndARunningRunKeepsItsOwn(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	run, _, err := dbtest.InsertRun(context.Background(), s.pool, "setup-run-1", "rw", "placeholder", 71)
	if err != nil {
		t.Fatal(err)
	}
	var v1 int64
	s.pool.QueryRow(context.Background(), `SELECT agent_version_id FROM ao.runs WHERE id=$1`, run).Scan(&v1)
	code, body := s.post(boss, "/agents/engineer/instructions", url.Values{"instructions": {"Do the work. Call submit_result when done."}})
	if code != 303 {
		t.Fatalf("save instructions: %d %s", code, body)
	}
	if n := s.count(`SELECT count(*) FROM ao.agent_versions av JOIN ao.agents a ON a.id=av.agent_id WHERE a.name='engineer'`); n != 2 {
		t.Fatalf("a save makes a second version, not an edit in place: %d versions", n)
	}
	var cur int64
	s.pool.QueryRow(context.Background(), `SELECT current_version_id FROM ao.agents WHERE name='engineer'`).Scan(&cur)
	var held int64
	s.pool.QueryRow(context.Background(), `SELECT agent_version_id FROM ao.runs WHERE id=$1`, run).Scan(&held)
	if held != v1 || cur == v1 {
		t.Fatalf("the running run keeps version %d, the next run uses %d: held %d", v1, cur, held)
	}
	if n := s.count(`SELECT count(*) FROM ao.history WHERE action='agent.saved' AND summary LIKE 'engineer: instructions saved (version 2)%'`); n != 1 {
		t.Fatalf("a history row says it: %d", n)
	}
	if code, _ := s.post(boss, "/agents/engineer/instructions", url.Values{"instructions": {"Do the work. Call submit_result when done."}}); code != 422 {
		t.Fatalf("saving the same text again is refused in words, got %d", code)
	}
	if code, _ := s.post(boss, "/agents/engineer/instructions", url.Values{"instructions": {"   "}}); code != 422 {
		t.Fatalf("empty instructions are refused: %d", code)
	}
	// the run page of the old run says version 1, and a new run would say version 2
	code, page := s.get(boss, "/runs/"+itoa(run))
	if code != 200 || !strings.Contains(page, `id="prov-agent"`) || !strings.Contains(page, "v1 ") || !strings.Contains(page, "fake-model") {
		t.Fatalf("run page: %d\n%s", code, page)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// The engineer moves to a free OpenRouter route by Config alone; a harness that cannot use the provider's login is refused in words, and nothing is written.
func TestConfigMovesAnAgentAndRefusesAWrongPair(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	code, body := s.post(boss, "/agents/engineer/config", url.Values{"provider": {"openrouter"}, "model": {"cohere/north-mini-code:free"}, "harness": {"pi"}, "effort": {"low"}, "max_turns": {"40"}, "max_output_tokens": {"4096"}})
	if code != 303 {
		t.Fatalf("move to openrouter: %d %s", code, body)
	}
	var prov, model, harness string
	var turns int
	s.pool.QueryRow(context.Background(), `SELECT pr.name, av.model, av.harness_name, av.max_turns FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id JOIN ao.providers pr ON pr.id=av.provider_id WHERE a.name='engineer'`).Scan(&prov, &model, &harness, &turns)
	if prov != "openrouter" || model != "cohere/north-mini-code:free" || harness != "pi" || turns != 40 {
		t.Fatalf("the next version carries the Config: %s %s %s %d", prov, model, harness, turns)
	}
	before := s.count(`SELECT count(*) FROM ao.agent_versions`)
	code, body = s.post(boss, "/agents/engineer/config", url.Values{"provider": {"anthropic-max"}, "model": {"claude-haiku-4-5"}, "harness": {"pi"}, "effort": {"low"}, "max_turns": {"40"}, "max_output_tokens": {"4096"}})
	if code != 422 || !strings.Contains(body, "cannot use provider anthropic-max") || s.count(`SELECT count(*) FROM ao.agent_versions`) != before {
		t.Fatalf("pi on a Max login is refused in words and writes nothing: %d\n%s", code, body)
	}
	code, body = s.post(boss, "/agents/engineer/config", url.Values{"provider": {"openrouter"}, "model": {"not-a-model"}, "harness": {"pi"}, "effort": {"low"}, "max_turns": {"40"}, "max_output_tokens": {"4096"}})
	if code != 422 || !strings.Contains(body, "no enabled model") {
		t.Fatalf("an unknown model: %d\n%s", code, body)
	}
	if code, _ = s.get(boss, "/setup"); code != 200 {
		t.Fatal("setup page")
	}
	_, ov := s.get(boss, "/setup")
	if !strings.Contains(ov, "openrouter") || !strings.Contains(ov, "cohere/north-mini-code:free") || !strings.Contains(ov, `data-agent="engineer"`) {
		t.Fatalf("the overview lists the agent with its provider and model:\n%s", ov)
	}
}

// The engineer's subagents may use a cheaper model of the SAME provider (fn-models): saved with the Config, empty by default, a model of another provider refused in words with nothing written.
func TestConfigSubagentModelIsSameProviderOnly(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	form := func(sub string) url.Values {
		return url.Values{"provider": {"anthropic-max"}, "model": {"claude-sonnet-5-5"}, "subagent_model": {sub}, "harness": {"claude"}, "effort": {"low"}, "max_turns": {"40"}, "max_output_tokens": {"4096"}}
	}
	cur := func() string {
		var m string
		s.pool.QueryRow(context.Background(), `SELECT av.subagent_model FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name='engineer'`).Scan(&m)
		return m
	}
	if cur() != "" {
		t.Fatalf("empty by default: %q", cur())
	}
	if code, body := s.post(boss, "/agents/engineer/config", form("claude-haiku-4-5")); code != 303 || cur() != "claude-haiku-4-5" {
		t.Fatalf("a model of the same provider is saved: %d %q\n%s", code, cur(), body)
	}
	before := s.count(`SELECT count(*) FROM ao.agent_versions`)
	code, body := s.post(boss, "/agents/engineer/config", form("cohere/north-mini-code:free"))
	if code != 422 || !strings.Contains(body, "not an enabled model of provider anthropic-max") || !strings.Contains(body, "belongs to openrouter") || s.count(`SELECT count(*) FROM ao.agent_versions`) != before || cur() != "claude-haiku-4-5" {
		t.Fatalf("another provider's model is refused in words and nothing is written: %d\n%s", code, body)
	}
	s.pool.Exec(context.Background(), `INSERT INTO ao.provider_models(provider_id,model,enabled) SELECT id,'claude-switched-off',false FROM ao.providers WHERE name='anthropic-max'`)
	code, body = s.post(boss, "/agents/engineer/config", form("claude-switched-off"))
	if code != 422 || !strings.Contains(body, "not an enabled model of provider anthropic-max") || cur() != "claude-haiku-4-5" {
		t.Fatalf("a model of the same provider that is switched off is refused: %d %q\n%s", code, cur(), body)
	}
	if code, _ := s.post(boss, "/agents/engineer/config", form("")); code != 303 || cur() != "" {
		t.Fatalf("emptied again: %d %q", code, cur())
	}
	if _, page := s.get(boss, "/agents/engineer/config"); !strings.Contains(page, `name="subagent_model"`) || !strings.Contains(page, "Pi ignores it") {
		t.Fatalf("the editor shows the field and says which harness uses it:\n%s", page)
	}
}

// Only the owner changes what runs: a member reads the page and is refused a save, in words, with nothing written.
func TestOnlyTheOwnerSaves(t *testing.T) {
	s := newSite(t)
	guest := s.client("guest")
	before := s.count(`SELECT count(*) FROM ao.agent_versions`)
	for _, p := range []string{"/agents/engineer/instructions", "/agents/engineer/config", "/agents/common", "/projects/demo/instructions", "/projects/demo/settings", "/settings/limits"} {
		if code, body := s.post(guest, p, url.Values{"instructions": {"x"}, "goals": {"x"}, "action": {"pause"}}); code != 403 || !strings.Contains(body, "Only the owner") {
			t.Errorf("%s: a member was not refused: %d %s", p, code, body)
		}
	}
	if s.count(`SELECT count(*) FROM ao.agent_versions`) != before || s.count(`SELECT count(*) FROM ao.settings WHERE key='paused' AND value='true'`) != 0 {
		t.Fatal("a refused save wrote something")
	}
	if code, page := s.get(guest, "/setup"); code != 200 || !strings.Contains(page, "engineer") {
		t.Fatalf("a member can read the setup: %d", code)
	}
	if _, page := s.get(guest, "/agents/engineer/instructions"); !strings.Contains(page, "Only the owner can change the setup") || strings.Contains(page, `id="save"`) {
		t.Fatalf("the editor shows no Save button to a member:\n%s", page)
	}
}

func TestCommonRulesProjectInstructionsAndSettings(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if code, b := s.post(boss, "/agents/common", url.Values{"instructions": {"Be brief."}}); code != 303 {
		t.Fatalf("common: %d %s", code, b)
	}
	if code, b := s.post(boss, "/projects/demo/instructions", url.Values{"instructions": {"Use the test environment."}}); code != 303 {
		t.Fatalf("project instructions: %d %s", code, b)
	}
	if n := s.count(`SELECT count(*) FROM ao.instruction_versions WHERE (project_id IS NULL AND version=2 AND body_md='Be brief.') OR (project_id=(SELECT id FROM ao.projects WHERE slug='demo') AND version=1)`); n != 2 {
		t.Fatalf("two new versions: %d", n)
	}
	// goals are needed to run, not to save: a save that leaves the project stopped goes through with empty goals; turning it on without them is refused in words with the link to the field
	if code, b := s.post(boss, "/projects/demo/settings", url.Values{"goals": {""}, "max_agents": {"2"}, "review_rounds": {"3"}, "wip_limit": {"1"}}); code != 303 {
		t.Fatalf("empty goals, project stopped: %d %s", code, b)
	}
	if code, b := s.post(boss, "/projects/demo/settings", url.Values{"goals": {""}, "max_agents": {"2"}, "review_rounds": {"3"}, "wip_limit": {"1"}, "active": {"on"}}); code != 422 || !strings.Contains(b, "goals") || !strings.Contains(b, `href="/projects/demo/settings#goals"`) {
		t.Fatalf("turning on with empty goals is refused with the link to the field: %d %s", code, b)
	}
	if code, b := s.post(boss, "/projects/demo/settings", url.Values{"goals": {"Ship it well."}, "max_agents": {"2"}, "review_rounds": {"3"}, "wip_limit": {"1"}, "active": {"on"}, "evidence_kind": {"files"}}); code != 303 {
		t.Fatalf("settings: %d %s", code, b)
	}
	// a running project is not left with empty goals either: the save is refused and the goals stay
	if code, b := s.post(boss, "/projects/demo/settings", url.Values{"goals": {""}, "max_agents": {"2"}, "review_rounds": {"3"}, "wip_limit": {"1"}, "active": {"on"}, "evidence_kind": {"files"}}); code != 422 || !strings.Contains(b, `href="/projects/demo/settings#goals"`) {
		t.Fatalf("an active project saved with empty goals: %d %s", code, b)
	}
	var goals string
	s.pool.QueryRow(context.Background(), `SELECT goals FROM ao.projects WHERE slug='demo'`).Scan(&goals)
	if goals != "Ship it well." || s.count(`SELECT count(*) FROM ao.history WHERE action='project.settings'`) != 3 { // the save with empty goals, and this one with its switch-on row
		t.Fatalf("goals %q", goals)
	}
}

// Review rounds may be empty, and empty means no limit (owner Q1, 2026-11-14): the field saves empty as NULL and shows it empty with its hint; a number still saves; 0 is refused.
func TestReviewRoundsSavesEmptyAsNoLimit(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	v := url.Values{"goals": {"Ship it well."}, "max_agents": {"2"}, "review_rounds": {""}, "wip_limit": {"1"}, "active": {"on"}}
	rounds := func() *int {
		var rr *int
		if err := s.pool.QueryRow(context.Background(), `SELECT review_rounds FROM ao.projects WHERE slug='demo'`).Scan(&rr); err != nil {
			t.Fatal(err)
		}
		return rr
	}
	if code, b := s.post(boss, "/projects/demo/settings", v); code != 303 {
		t.Fatalf("an empty Review rounds saves: %d %s", code, b)
	}
	if rr := rounds(); rr != nil {
		t.Fatalf("empty is stored as no value: %d", *rr)
	}
	if code, page := s.get(boss, "/projects/demo/settings"); code != 200 || !strings.Contains(page, `name="review_rounds" type="number" min="1" value=""`) || !strings.Contains(page, "empty: no limit") {
		t.Fatalf("the field shows empty, with its hint: %d %s", code, page)
	}
	v.Set("review_rounds", "4")
	if code, b := s.post(boss, "/projects/demo/settings", v); code != 303 {
		t.Fatalf("a number saves: %d %s", code, b)
	}
	if rr := rounds(); rr == nil || *rr != 4 {
		t.Fatalf("Review rounds 4: %v", rr)
	}
	v.Set("review_rounds", "0")
	if code, b := s.post(boss, "/projects/demo/settings", v); code != 422 || !strings.Contains(b, "or empty for no limit") {
		t.Fatalf("0 is refused in words: %d %s", code, b)
	}
}

// The project's evidence kind is shown and edited on its settings screen, by the owner only; a kind the product cannot judge, or web without a site address, is refused in words.
func TestTheEvidenceKindIsShownAndEditedOnTheProjectSettings(t *testing.T) {
	s := newSite(t)
	boss, guest := s.client("boss"), s.client("guest")
	base := url.Values{"goals": {"Ship it well."}, "max_agents": {"2"}, "review_rounds": {"3"}, "wip_limit": {"1"}, "active": {"on"}}
	with := func(kv ...string) url.Values {
		v := url.Values{}
		for k, x := range base {
			v[k] = x
		}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v
	}
	ev := func() string {
		var e string
		s.pool.QueryRow(context.Background(), `SELECT evidence::text FROM ao.projects WHERE slug='demo'`).Scan(&e)
		return e
	}
	if _, page := s.get(boss, "/projects/demo/settings"); !strings.Contains(page, `id="evidence_kind"`) || !strings.Contains(page, `value="files" selected`) {
		t.Fatalf("the settings show the declared kind:\n%s", page)
	}
	if code, b := s.post(boss, "/projects/demo/settings", with("evidence_kind", "web")); code != 422 || !strings.Contains(b, "needs the address of the site") || !strings.Contains(ev(), `"files"`) {
		t.Fatalf("web without an address is refused in words and nothing changes: %d %s", code, ev())
	}
	if code, b := s.post(boss, "/projects/demo/settings", with("evidence_kind", "cli")); code != 422 || !strings.Contains(b, "not one the product can judge") {
		t.Fatalf("a kind with no rule is refused in words: %d", code)
	}
	if code, b := s.post(boss, "/projects/demo/settings", with("evidence_kind", "web", "evidence_url", "https://shop.example.test/", "evidence_pages", "https://shop.example.test/a\n\nhttps://shop.example.test/b\n")); code != 303 {
		t.Fatalf("save web: %d %s", code, b)
	}
	var kind, u, pages string
	s.pool.QueryRow(context.Background(), `SELECT evidence->>'kind', evidence->>'url', evidence->'pages'->>1 FROM ao.projects WHERE slug='demo'`).Scan(&kind, &u, &pages)
	if kind != "web" || u != "https://shop.example.test/" || pages != "https://shop.example.test/b" {
		t.Fatalf("stored %s", ev())
	}
	if _, page := s.get(boss, "/projects/demo/settings"); !strings.Contains(page, `value="web" selected`) || !strings.Contains(page, "https://shop.example.test/") {
		t.Fatalf("the saved kind and address are shown:\n%s", page)
	}
	if code, _ := s.post(boss, "/projects/demo/settings", with("evidence_kind", "")); code != 303 || ev() != `{"kind": ""}` { // stored as a decision, not as the {} of never declared (the seed's refill leaves it)
		t.Fatalf("undeclared is a choice the owner can make: %d %s", code, ev())
	}
	if _, page := s.get(boss, "/projects/demo/settings"); !strings.Contains(page, "not declared") {
		t.Fatal("an undeclared project says so")
	}
	if code, _ := s.post(guest, "/projects/demo/settings", with("evidence_kind", "files")); code == 303 || ev() != `{"kind": ""}` {
		t.Fatalf("a member cannot set the kind: %d %s", code, ev())
	}
}

// Pause: new containers stop (the setting the engine reads), the banner on every page says so and the owner can resume from it; Resume undoes it; both leave a history row.
func TestPauseAndResume(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if code, _ := s.post(boss, "/settings/limits", url.Values{"action": {"pause"}}); code != 303 {
		t.Fatal("pause")
	}
	if s.count(`SELECT count(*) FROM ao.settings WHERE key='paused' AND value='true'`) != 1 {
		t.Fatal("the setting the engine reads is true")
	}
	if _, page := s.get(boss, "/setup"); !strings.Contains(page, `id="paused-banner"`) || !strings.Contains(page, `id="resume"`) {
		t.Fatalf("every page carries the banner with the Resume button:\n%s", page)
	}
	if code, _ := s.post(boss, "/settings/limits", url.Values{"action": {"resume"}, "next": {"/setup"}}); code != 303 {
		t.Fatal("resume")
	}
	if _, page := s.get(boss, "/setup"); strings.Contains(page, `id="paused-banner"`) || s.count(`SELECT count(*) FROM ao.history WHERE action='settings.paused'`) != 2 {
		t.Fatal("resumed, two history rows")
	}
	if code, _ := s.post(boss, "/settings/limits", url.Values{"action": {"explode"}}); code != 400 {
		t.Fatalf("an unknown action: %d", code)
	}
}

// The run page says what ran, shows the log that was collected, offers Cancel while the run is live and Re-run when it ended badly; the stream resumes after the last line the client saw.
func TestRunPageLogCancelAndStream(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	ctx := context.Background()
	run, _, err := dbtest.InsertRun(ctx, s.pool, "page-run-1", "rw", "placeholder", 72)
	if err != nil {
		t.Fatal(err)
	}
	s.pool.Exec(ctx, `INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,1,'step_start','turn'),($1,2,'a','I read the file'),($1,3,'tool','bash cat facts.txt')`, run)
	s.pool.Exec(ctx, `UPDATE ao.runs SET status='running', started_at=now(), role_hashes='{"goals":"aaaaaaaaaaaaaaaa","agent":"bbbbbbbbbbbbbbbb","role_md":"cccccccccccccccc"}' WHERE id=$1`, run)
	code, page := s.get(boss, "/runs/"+itoa(run))
	if code != 200 {
		t.Fatalf("%d", code)
	}
	for _, want := range []string{`id="prov-image"`, `id="prov-harness"`, `id="prov-hashes"`, "aaaaaaaaaaaa", "I read the file", "bash cat facts.txt", `id="run-cancel"`, `/runs/` + itoa(run) + `/log/stream?since=3`} {
		if !strings.Contains(page, want) {
			t.Errorf("the run page lacks %q", want)
		}
	}
	if strings.Contains(page, `id="run-rerun"`) {
		t.Error("a live run is cancelled, not re-run")
	}
	s.pool.Exec(ctx, `UPDATE ao.runs SET status='failed', reason='exit 13', fail_tag='INFRA', ended_at=now() WHERE id=$1`, run)
	_, page = s.get(boss, "/runs/"+itoa(run))
	if !strings.Contains(page, `id="run-rerun"`) || strings.Contains(page, `id="run-cancel"`) || !strings.Contains(page, "exit 13") {
		t.Errorf("an ended run offers Re-run and says why it ended")
	}
	// the stream: only the lines after the last id the client had
	req, _ := http.NewRequest("GET", s.srv.URL+"/runs/"+itoa(run)+"/log/stream", nil)
	req.Header.Set("Last-Event-ID", "2")
	cctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	resp, err := boss.Do(req.WithContext(cctx))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "bash cat facts.txt") || strings.Contains(string(b), "I read the file") || !strings.Contains(string(b), "id: 3") {
		t.Errorf("the stream resumes after line 2 and sends line 3 once:\n%s", b)
	}
	if code, _ := s.get(boss, "/runs/99999"); code != 404 {
		t.Errorf("an unknown run is 404, got %d", code)
	}
}

// Finding 7 of the slice-3 review: the goals were overwritten in place, so nothing said what an earlier run was told. They are versioned like the other Setup texts: every change is a new
// version with who and when, the same text is not a new version, a run is bound to the version current when it started, and the settings page lists them.
func TestGoalsAreVersionedLikeTheOtherSetupTexts(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	save := func(g string) int {
		code, _ := s.post(boss, "/projects/demo/settings", url.Values{"goals": {g}, "max_agents": {"2"}, "review_rounds": {"3"}, "wip_limit": {"1"}, "active": {"on"}})
		return code
	}
	v := func() int {
		return s.count(`SELECT count(*) FROM ao.goals_versions WHERE project_id=(SELECT id FROM ao.projects WHERE slug='demo')`)
	}
	before := v() // the seed's own goals are version 1
	if before != 1 {
		t.Fatalf("the seeded goals are version 1, found %d versions", before)
	}
	if save("Ship it well.") != 303 || v() != before+1 {
		t.Fatalf("a changed text is a new version: %d", v())
	}
	if save("Ship it well.") != 303 || v() != before+1 {
		t.Fatalf("the same text again is no new version: %d", v())
	}
	if save("Ship it well, and fast.") != 303 || v() != before+2 {
		t.Fatalf("a second change: %d", v())
	}
	if n := s.count(`SELECT count(*) FROM ao.goals_versions gv JOIN ao.actors a ON a.id=gv.created_by WHERE gv.project_id=(SELECT id FROM ao.projects WHERE slug='demo') AND gv.version=2 AND a.name='boss' AND gv.body_md='Ship it well.' AND gv.sha<>''`); n != 1 {
		t.Fatalf("version 2 records who saved it and what: %d", n)
	}
	if _, err := s.pool.Exec(context.Background(), `UPDATE ao.goals_versions SET body_md='changed in place' WHERE version=2`); err == nil {
		t.Error("a version of the goals was changed in place")
	}
	_, page := s.get(boss, "/projects/demo/settings")
	if !strings.Contains(page, "v3") || !strings.Contains(page, "v2") || !strings.Contains(page, "boss") {
		t.Fatalf("the settings page lists the versions with who saved them:\n%s", page)
	}
}

// M5.1: the owner can read the seeded role texts and the common rules on Setup, whole.
func TestTheSeededRoleTextsCanBeReadOnSetup(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	for name, want := range map[string]string{"architect": "add_criterion", "engineer": "check script", "reviewer": "Follow-ups:", "tester": "bug"} {
		code, body := s.get(boss, "/agents/"+name+"/instructions")
		if code != 200 || !strings.Contains(body, want) {
			t.Errorf("/agents/%s/instructions: %d, does not show %q", name, code, want)
		}
	}
	if code, body := s.get(boss, "/agents/common"); code != 200 || !strings.Contains(body, "outrank the task") {
		t.Errorf("/agents/common: %d, does not show the common rules", code)
	}
}

// The MCP box left project Settings for Resources → Tool servers (design v3 M3 §7.4): its three routes answer 308 to the same action there, the settings page links there
// and to the Environment form, which answers the slots. A server is added there and checked once; a slotted one is not removed. Needs the database.
func TestTheToolServerEditorMovedOffProjectSettings(t *testing.T) {
	s := newSite(t)
	boss, guest := s.client("boss"), s.client("guest")
	for from, to := range map[string]string{"/projects/demo/mcp": "/integrations/tools", "/projects/demo/mcp/check": "/integrations/tools/check", "/projects/demo/mcp/remove": "/integrations/tools/remove"} {
		req, _ := http.NewRequest("POST", s.srv.URL+from, strings.NewReader("name=x"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", s.srv.URL)
		resp, err := boss.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 308 || resp.Header.Get("Location") != to {
			t.Errorf("POST %s: %d to %q, want 308 to %s", from, resp.StatusCode, resp.Header.Get("Location"), to)
		}
	}
	add := url.Values{"new": {"1"}, "name": {"notes"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "tools": {"recall\nlearn"}, "sign_in": {"none"}}
	if code, _ := s.post(guest, "/integrations/tools", add); code != 403 || s.count(`SELECT count(*) FROM ao.mcp_servers WHERE name='notes'`) != 0 {
		t.Fatalf("a member registered a server: %d", code)
	}
	if code, b := s.post(boss, "/integrations/tools", url.Values{"new": {"1"}, "name": {"notes"}, "transport": {"http"}, "url": {"ftp://x"}}); code != 422 || !strings.Contains(b, "http://") || s.count(`SELECT count(*) FROM ao.mcp_servers WHERE name='notes'`) != 0 {
		t.Fatalf("a bad address: %d %s", code, b)
	}
	if code, b := s.post(boss, "/integrations/tools", add); code != 303 {
		t.Fatalf("add: %d %s", code, b)
	}
	if len(s.checked) != 1 || s.checked[0] != "notes" {
		t.Fatalf("the save did not ask the broker to check the server once: %v", s.checked)
	}
	dbtest.Slots(t, context.Background(), s.pool, "demo", `jsonb_build_object('target', (SELECT id FROM ao.mcp_servers WHERE name='notes'))`)
	if s.count(`SELECT count(*) FROM ao.mcp_servers WHERE name='notes' AND tools='{recall,learn}' AND written_by IS NOT NULL AND project_id IS NULL`) != 1 {
		t.Fatal("the row is written as the form said")
	}
	_, page := s.get(boss, "/projects/demo/settings")
	if strings.Contains(page, `action="/projects/demo/mcp"`) || strings.Contains(page, `action="/projects/demo/mcp/slot"`) || !strings.Contains(page, `href="/projects/demo/container#env-slots"`) {
		t.Fatalf("the settings have no tool server or slot editor of their own, and link to the Container tab:\n%s", page)
	}
	if code, _ := s.post(boss, "/integrations/tools/remove", url.Values{"name": {"notes"}}); code != 409 { // the slot still names it
		t.Fatalf("a server a slot names was removed: %d", code)
	}
	if _, page := s.get(boss, "/setup"); !strings.Contains(page, `href="/integrations/tools/notes"`) {
		t.Fatal("the Setup overview links each server to its page")
	}
}

// A server picks the tool credentials of its scope (design v3 M3 §3.5): a project's credential only on that project's own server, refused in words otherwise. Needs the database.
func TestAnotherProjectsSecretIsRefusedWhenAServerIsSaved(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('other-pw','projects/other/site-mcp','password'), ('demo-pw','projects/demo/site-mcp','password')`); err != nil {
		t.Fatal(err)
	}
	save := func(secret, scope string, isNew bool) (int, string) {
		v := url.Values{"name": {"site"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "sign_in": {"fixed"}, "cred": {secret}, "scope": {scope}}
		if secret == "" {
			v.Set("sign_in", "none")
		}
		if isNew {
			v.Set("new", "1")
		}
		return s.post(boss, "/integrations/tools", v)
	}
	if code, b := save("", "", true); code != 303 {
		t.Fatalf("control: add: %d %s", code, b)
	}
	for _, c := range []struct{ secret, scope string }{{"other-pw", ""}, {"other-pw", "demo"}, {"demo-pw", ""}} {
		if code, b := save(c.secret, c.scope, false); code != 422 || !strings.Contains(html.UnescapeString(b), "belongs to project") || s.count(`SELECT count(*) FROM ao.mcp_servers WHERE name='site' AND rw_secret_ref_id IS NULL`) != 1 {
			t.Fatalf("%s on a server of scope %q: %d %s", c.secret, c.scope, code, b)
		}
	}
	if code, b := save("demo-pw", "demo", false); code != 303 {
		t.Fatalf("control: the project's own secret on its own server: %d %s", code, b)
	}
}

// Binding (design 4.2): a project is turned on only if it can run its workflow; the refusal is in words, nothing is saved, and a save that leaves it stopped is not in the way. A
// project whose workflow it can run saves as before.
func TestAProjectIsTurnedOnOnlyIfItCanRunItsWorkflow(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	ctx := context.Background()
	dbtest.Project(t, ctx, s.pool, "software", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id,active) SELECT 'bare','BAR','software',w.id,false FROM ao.workflows w WHERE w.slug='software' RETURNING id`)
	form := func(on bool) url.Values {
		v := url.Values{"goals": {"Ship it well."}, "max_agents": {"2"}, "review_rounds": {"3"}, "wip_limit": {"1"}, "evidence_kind": {"files"}} // a project with a tester is turned on once it declares what a pass rests on
		if on {
			v.Set("active", "on")
		}
		return v
	}
	active := func(slug string) (a bool) {
		s.pool.QueryRow(ctx, `SELECT active FROM ao.projects WHERE slug=$1`, slug).Scan(&a)
		return
	}
	code, body := s.post(boss, "/projects/bare/settings", form(true))
	if code != 422 || !strings.Contains(body, "cannot be turned on yet") || !strings.Contains(body, "code host or connector") || active("bare") {
		t.Fatalf("turning on a project that cannot run its workflow is refused in words and nothing is saved: %d active=%v\n%s", code, active("bare"), body)
	}
	if code, body := s.post(boss, "/projects/bare/settings", form(false)); code != 303 {
		t.Fatalf("a save that leaves it stopped goes through: %d %s", code, body)
	}
	// journey 3.7: a fresh project has no goals; the owner who follows the plan page's link saves the evidence kind and nothing else was asked of them
	s.pool.Exec(ctx, `UPDATE ao.projects SET goals='', evidence='{}' WHERE slug='bare'`)
	justKind := form(false)
	justKind.Del("goals")
	if code, body := s.post(boss, "/projects/bare/settings", justKind); code != 303 {
		t.Fatalf("the evidence kind saves on a project with no goals: %d %s", code, body)
	}
	var kind string
	s.pool.QueryRow(ctx, `SELECT coalesce(evidence->>'kind','') FROM ao.projects WHERE slug='bare'`).Scan(&kind)
	if kind != "files" {
		t.Fatalf("the kind was not saved: %q", kind)
	}
	// a workflow it can run: bind it, then turn it on
	own := func(template string) { // the project's own workflow takes the template's current version (a project points only at a workflow of its own, 0704)
		if _, err := s.pool.Exec(ctx, `UPDATE ao.workflows w SET current_version_id=(SELECT t.current_version_id FROM ao.workflows t WHERE t.slug=$1 AND t.kind='template') FROM ao.projects p WHERE p.slug='bare' AND w.id=p.workflow_id`, template); err != nil {
			t.Fatal(err)
		}
	}
	own("skeleton")
	if code, body := s.post(boss, "/projects/bare/settings", form(true)); code != 303 || !active("bare") {
		t.Fatalf("a project that can run its workflow is turned on: %d active=%v\n%s", code, active("bare"), body)
	}
	// a workflow with a tester and no declared evidence kind: turning it on is refused in the proof's own words, with the link to the field, and nothing (the kind too) is saved
	s.pool.Exec(ctx, `UPDATE ao.projects SET active=false WHERE slug='bare'`)
	noKind := form(true)
	noKind.Set("evidence_kind", "")
	if code, body := s.post(boss, "/projects/bare/settings", noKind); code != 422 || !strings.Contains(body, "declares no evidence kind") || !strings.Contains(body, `href="/projects/bare/settings#evidence_kind"`) || active("bare") {
		t.Fatalf("turning on with no evidence kind is refused in words with the link to the field: %d active=%v\n%s", code, active("bare"), body)
	}
	// its connector taken away (the seed or an operator does; no screen does) while its workflow takes restore points: turning it on again is refused
	own("software")
	s.pool.Exec(ctx, `UPDATE ao.projects SET connector=NULL, active=false WHERE slug='bare'`)
	if code, body := s.post(boss, "/projects/bare/settings", form(true)); code != 422 || !strings.Contains(body, "code host or connector") || active("bare") {
		t.Fatalf("no connector for a workflow that takes restore points: %d\n%s", code, body)
	}
}

// stubCatalog is the broker's list of installed connectors.
type stubCatalog []connector.Offered

func (c stubCatalog) Installed(context.Context) ([]connector.Offered, error) { return c, nil }

var testCatalog wfbind.Catalog

var wpLike = connector.Offered{Name: "wp-like", Manifest: connector.Manifest{
	Verbs: []string{"manifest", "check", "restore_point", "verify", "restore", "publish", "effect_check", "health"}, ConfigKeys: []string{"site_url", "volatile_patterns"},
	ConfigDefaults: map[string]any{"volatile_patterns": []any{"nonce=[a-f0-9]+"}}}}

// The settings page picks among the installed connectors, saves only the owner's overrides (the connector's defaults are shown, not copied), refuses a key the connector does not
// declare, and refuses to take away the connector a running project's workflow needs. A member cannot change any of it.
func TestAProjectPicksAnInstalledConnectorAndEditsItsConfig(t *testing.T) {
	testCatalog = stubCatalog{wpLike, {Name: "other", Manifest: connector.Manifest{Verbs: []string{"manifest"}}}}
	t.Cleanup(func() { testCatalog = nil })
	s := newSite(t)
	boss, guest := s.client("boss"), s.client("guest")
	ctx := context.Background()
	form := func(kv ...string) url.Values {
		v := url.Values{"goals": {"Ship it well."}, "max_agents": {"2"}, "review_rounds": {"3"}, "wip_limit": {"1"}, "connector_set": {"1"}, "evidence_kind": {"files"}}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v
	}
	if _, page := s.get(boss, "/projects/demo/settings"); !strings.Contains(page, `<option value="wp-like"`) || !strings.Contains(page, `<option value="other"`) || !strings.Contains(page, "none (no outside system") || !strings.Contains(page, "offers manifest, check, restore_point") {
		t.Fatalf("the picker lists the installed connectors, by name and verbs, and none:\n%s", page)
	}
	if code, _ := s.post(guest, "/projects/demo/settings", form("connector", "wp-like")); code != 403 {
		t.Fatalf("a member changed the connector: %d", code)
	}
	conn := func() (c, cfg string) {
		s.pool.QueryRow(ctx, `SELECT coalesce(connector,''), connector_config::text FROM ao.projects WHERE slug='demo'`).Scan(&c, &cfg)
		return
	}
	if code, b := s.post(boss, "/projects/demo/settings", form("connector", "nope")); code != 422 || !strings.Contains(html.UnescapeString(b), `No connector "nope" is installed`) {
		t.Fatalf("a connector that is not installed: %d %s", code, b)
	}
	if code, b := s.post(boss, "/projects/demo/settings", form("connector", "wp-like", "active", "on")); code != 303 {
		t.Fatalf("select: %d %s", code, b)
	}
	if c, cfg := conn(); c != "wp-like" || cfg != "{}" {
		t.Fatalf("selected, and the default is NOT copied into the row: %q %s", c, cfg)
	}
	if _, page := s.get(boss, "/projects/demo/settings"); !strings.Contains(page, `name="cfg_volatile_patterns"`) || !strings.Contains(page, `default: [&#34;nonce=[a-f0-9]&#43;&#34;]`) {
		t.Fatalf("the connector's keys are shown with their defaults:\n%s", page)
	}
	if code, b := s.post(boss, "/projects/demo/settings", form("connector", "wp-like", "active", "on", "cfg_command", "x")); code != 422 || !strings.Contains(html.UnescapeString(b), `does not declare the config key "command"`) {
		t.Fatalf("an undeclared key: %d %s", code, b)
	}
	if code, b := s.post(boss, "/projects/demo/settings", form("connector", "wp-like", "active", "on", "cfg_site_url", "/etc/passwd")); code != 422 || !strings.Contains(html.UnescapeString(b), "looks like a path or a command") {
		t.Fatalf("a path: %d %s", code, b)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO ao.secret_refs(name, bao_path, bao_field, connector_only) VALUES ('a-secret-name','projects/demo/wp','user', true)`); err != nil {
		t.Fatal(err)
	}
	if code, b := s.post(boss, "/projects/demo/settings", form("connector", "wp-like", "active", "on", "cfg_site_url", "https://x.example.test/", "cfg_secrets", "SITE_USER=a-secret-name")); code != 303 {
		t.Fatalf("config: %d %s", code, b)
	}
	if _, cfg := conn(); !strings.Contains(cfg, `"site_url": "https://x.example.test/"`) || !strings.Contains(cfg, `"SITE_USER": "a-secret-name"`) || strings.Contains(cfg, "volatile") {
		t.Fatalf("only the overrides are stored: %s", cfg)
	}
	if s.count(`SELECT count(*) FROM ao.history WHERE action='project.connector' AND summary LIKE '%wp-like%'`) != 2 {
		t.Errorf("every change of the connector is in the journal")
	}
	// a running project whose workflow takes restore points and publishes cannot lose its connector
	if _, err := s.pool.Exec(ctx, `UPDATE ao.workflows w SET current_version_id=(SELECT t.current_version_id FROM ao.workflows t WHERE t.slug='software' AND t.kind='template') FROM ao.projects p WHERE p.slug='demo' AND w.id=p.workflow_id`); err != nil {
		t.Fatal(err) // the project's own workflow takes the software template's version
	}
	dbtest.Slots(t, ctx, s.pool, "demo", `'{"target":1,"playwright":1}'`)
	if _, err := s.pool.Exec(ctx, `UPDATE ao.projects SET active=true WHERE slug='demo'`); err != nil {
		t.Fatal(err)
	}
	if code, b := s.post(boss, "/projects/demo/settings", form("connector", "", "active", "on")); code != 422 || !strings.Contains(html.UnescapeString(b), "code host or connector") {
		t.Fatalf("removing the connector the workflow needs, on a running project: %d %s", code, b)
	}
	if c, _ := conn(); c != "wp-like" {
		t.Fatalf("the refused save changed the connector to %q", c)
	}
	if code, b := s.post(boss, "/projects/demo/settings", form("connector", "wp-like", "active", "on")); code != 303 {
		t.Fatalf("control: the connector it has satisfies the workflow: %d %s", code, b)
	}
	if code, b := s.post(boss, "/projects/demo/settings", form("connector", "other", "active", "on")); code != 422 || !strings.Contains(html.UnescapeString(b), `does not offer`) {
		t.Fatalf("a connector that lacks the verbs the workflow needs: %d %s", code, b)
	}
	if code, _ := s.post(boss, "/projects/demo/settings", form("connector", "", "active", "")); code != 303 {
		t.Fatalf("stopping the project, the connector can go")
	}
}

// R2-1 of acceptance run 2: a site server behind basic auth is made on the Tool servers page, with a user name and a password of the project's own; the row holds both refs and the
// form shows them by name. A user name of another project is refused by the same rule as the password. Needs the database.
func TestABasicAuthServerIsSavedWithItsUserSecretOnTheForm(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('projects/demo/site-login/username','projects/demo/site-login','username'), ('projects/demo/site-login/password','projects/demo/site-login','password'), ('projects/other/site-login/username','projects/other/site-login','username')`); err != nil {
		t.Fatal(err)
	}
	form := func(user string) url.Values {
		return url.Values{"new": {"1"}, "name": {"sitepw"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "scope": {"demo"}, "sign_in": {"basic"}, "cred": {"projects/demo/site-login/password"}, "user": {user}}
	}
	if code, b := s.post(boss, "/integrations/tools", form("projects/other/site-login/username")); code != 422 || !strings.Contains(html.UnescapeString(b), "belongs to project") || s.count(`SELECT count(*) FROM ao.mcp_servers WHERE name='sitepw'`) != 0 {
		t.Fatalf("another project's user secret: %d %s", code, b)
	}
	if code, b := s.post(boss, "/integrations/tools", form("projects/demo/site-login/username")); code != 303 {
		t.Fatalf("basic server with the project's own secrets: %d %s", code, b)
	}
	if s.count(`SELECT count(*) FROM ao.mcp_servers m JOIN ao.secret_refs u ON u.id=m.user_secret_ref_id JOIN ao.secret_refs c ON c.id=m.rw_secret_ref_id WHERE m.name='sitepw' AND m.auth_scheme='basic' AND u.bao_field='username' AND c.bao_field='password'`) != 1 {
		t.Fatal("the row holds the basic scheme, the username ref and the password ref")
	}
	if _, page := s.get(boss, "/integrations/tools/sitepw"); !strings.Contains(page, `<option value="projects/demo/site-login/username" selected>`) || !strings.Contains(page, `<option value="basic" selected>`) {
		t.Fatalf("the form shows the user name and the sign-in the server holds:\n%s", page)
	}
}

// R2-3: a server a project's slot names is checked on every save, for each secret it names, against that project too; and it cannot become another project's own while the
// slot names it. Needs the database.
func TestASlottedServerCannotBeEditedToAnotherProjectsSecret(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('second-pw','projects/second/site-mcp','password'), ('demo-pw','projects/demo/site-mcp','password')`); err != nil {
		t.Fatal(err)
	}
	save := func(secret, scope string, isNew bool) (int, string) {
		v := url.Values{"name": {"site"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "sign_in": {"fixed"}, "cred": {secret}, "scope": {scope}}
		if isNew {
			v.Set("new", "1")
		}
		return s.post(boss, "/integrations/tools", v)
	}
	if code, b := save("demo-pw", "demo", true); code != 303 {
		t.Fatalf("control: demo's own server with demo's secret: %d %s", code, b)
	}
	dbtest.Slots(t, context.Background(), s.pool, "demo", `jsonb_build_object('target', (SELECT id FROM ao.mcp_servers WHERE name='site'))`)
	if code, b := save("second-pw", "second", false); code != 422 || s.count(`SELECT count(*) FROM ao.mcp_servers m JOIN ao.secret_refs r ON r.id=m.rw_secret_ref_id WHERE m.name='site' AND r.name='demo-pw'`) != 1 {
		t.Fatalf("a slotted server edited to another project's secret and scope: %d %s", code, b)
	}
}

// fn-ui1 item 5: the Model and Subagent model fields offer exactly the selected provider's enabled models, from the one list save validates against. Live, the datalist offered every provider's models,
// filtered by the text already typed, and save refused the ones of another provider.
func TestConfigFormOffersExactlyWhatSaveAccepts(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	ctx := context.Background()
	s.pool.Exec(ctx, `INSERT INTO ao.provider_models(provider_id,model,enabled) SELECT id,'claude-switched-off',false FROM ao.providers WHERE name='anthropic-max'`)
	options := func(page, id string) (out []string) {
		sel := regexp.MustCompile(`(?s)<select[^>]*id="` + id + `".*?</select>`).FindString(page)
		for _, m := range regexp.MustCompile(`<option value="([^"]*)"`).FindAllStringSubmatch(sel, -1) {
			if !strings.HasPrefix(m[1], "latest:") { // the "Latest" choices above the ids: latest_test.go
				out = append(out, m[1])
			}
		}
		return out
	}
	enabled := func(provider string) (out []string) {
		rows, _ := s.pool.Query(ctx, `SELECT pm.model FROM ao.provider_models pm JOIN ao.providers p ON p.id=pm.provider_id WHERE p.name=$1 AND pm.enabled ORDER BY pm.model`, provider)
		defer rows.Close()
		for rows.Next() {
			var m string
			rows.Scan(&m)
			out = append(out, m)
		}
		return out
	}
	for _, p := range []string{"anthropic-max", "openrouter"} {
		want := enabled(p)
		if len(want) == 0 {
			t.Fatalf("provider %s has no enabled model in the seed", p)
		}
		code, frag := s.get(boss, "/agents/engineer/config/models?provider="+p)
		if code != 200 || !reflect.DeepEqual(options(frag, "model"), want) || !reflect.DeepEqual(options(frag, "subagent_model"), append([]string{""}, want...)) || !strings.Contains(frag, `href="/integrations/providers/`+p+`/models"`) {
			t.Errorf("provider %s: the model fields offer %v / %v, want %v (and an empty subagent option, and the Manage models link):\n%s", p, options(frag, "model"), options(frag, "subagent_model"), want, frag)
		}
	}
	_, page := s.get(boss, "/agents/engineer/config")
	var own string
	s.pool.QueryRow(ctx, `SELECT p.name FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id JOIN ao.providers p ON p.id=av.provider_id WHERE a.name='engineer'`).Scan(&own)
	if got := options(page, "model"); !reflect.DeepEqual(got, enabled(own)) || strings.Contains(page, "cohere/north-mini-code:free") || strings.Contains(page, `list="models"`) {
		t.Errorf("the engineer's page offers %v, want only %s's enabled models", got, own)
	}
	form := func(model string) url.Values {
		return url.Values{"provider": {"anthropic-max"}, "model": {model}, "subagent_model": {""}, "harness": {"claude"}, "effort": {"low"}, "max_turns": {"40"}, "max_output_tokens": {"4096"}}
	}
	for _, m := range enabled("anthropic-max") {
		if code, body := s.post(boss, "/agents/engineer/config", form(m)); code != 303 {
			t.Errorf("save refuses the offered model %q: %d\n%s", m, code, body)
		}
	}
	for _, m := range []string{"claude-switched-off", "cohere/north-mini-code:free"} {
		if code, _ := s.post(boss, "/agents/engineer/config", form(m)); code != 422 {
			t.Errorf("save accepts %q, which the form does not offer: %d", m, code)
		}
	}
}

// What the tools say is shown beside the matrix (owner principle: a rule that influences the agents and that the owner cannot see is a hidden trap): each granted factory tool with
// the description the agent reads in its tool list (pkg/broker) and its ready.md line, and the grade sentence for an agent that may grade. ONE source: contract.FactoryLine, contract.GradeLine.
func TestConfigShowsWhatTheToolsSayToTheAgent(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	_, page := s.get(boss, "/agents/engineer/config")
	page = html.UnescapeString(page)
	for _, tool := range []string{"submit_result", "ask_owner"} {
		if !strings.Contains(page, `data-tool="`+tool+`"`) || !strings.Contains(page, broker.FactoryToolDesc(tool)) || !strings.Contains(page, "ready.md: "+contract.FactoryLine[tool]) {
			t.Fatalf("the engineer's Config lacks the texts of %s:\n%s", tool, page)
		}
	}
	if strings.Contains(page, contract.GradeLine) {
		t.Fatal("the engineer may not grade: no grade sentence")
	}
	if _, page := s.get(boss, "/agents/tester/config"); !strings.Contains(html.UnescapeString(page), "ready.md: "+contract.GradeLine) {
		t.Fatalf("the tester may grade: the grade sentence is shown:\n%s", page)
	}
}

// The Config form shows the permission matrix as two small tables and saves it as a new version like every other field: a field is ro or rw, an action is a checkbox, submit_result is always on.
func TestConfigSavesThePermissionMatrixAsANewVersion(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	_, page := s.get(boss, "/agents/engineer/config")
	for _, want := range []string{`name="field.description"`, `name="field.criteria_text"`, `name="field.criteria_grades"`, `name="action.ask_owner"`, `name="action.create_card"`, `name="action.create_card_any_project"`, "Submit result (always on)", "AC pass", "Create cards", "Create cards in any project", "create_card project"} {
		if !strings.Contains(page, want) {
			t.Fatalf("the Config form lacks %s:\n%s", want, page)
		}
	}
	if strings.Contains(page, `id="perm_create_card_any_project" name="action.create_card_any_project" value="on" checked`) {
		t.Fatal("create_card_any_project is off for a version saved before it existed")
	}
	before := s.count(`SELECT count(*) FROM ao.agent_versions`)
	code, body := s.post(boss, "/agents/engineer/config", url.Values{"provider": {"anthropic-max"}, "model": {"claude-sonnet-5-5"}, "harness": {"claude"}, "effort": {"low"}, "max_turns": {"40"}, "max_output_tokens": {"4096"},
		"field.description": {"rw"}, "field.criteria_text": {"ro"}, "field.criteria_grades": {"rw"}, "action.ask_owner": {"off", "on"}, "action.file_decision": {"off", "on"}, "action.create_card": {"off"}, "action.attach_evidence": {"off"}})
	if code != 303 {
		t.Fatalf("save: %d %s", code, body)
	}
	if s.count(`SELECT count(*) FROM ao.agent_versions`) != before+1 {
		t.Fatal("the save is one new version")
	}
	var got string
	s.pool.QueryRow(context.Background(), `SELECT av.permissions::text FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name='engineer'`).Scan(&got)
	var p contract.Perms
	if err := json.Unmarshal([]byte(got), &p); err != nil || !p.Rw("description") || p.Rw("criteria_text") || !p.Grades() || !p.Actions["ask_owner"] || !p.Actions["file_decision"] || p.Actions["create_card"] || p.Actions["attach_evidence"] {
		t.Fatalf("the new version holds the matrix as saved: %s (%v)", got, err)
	}
	// a POST that carries no matrix keys keeps the rights; a key that is present changes only itself (an unchecked box arrives as its hidden "off")
	code, body = s.post(boss, "/agents/engineer/config", url.Values{"provider": {"anthropic-max"}, "model": {"claude-haiku-4-5"}, "harness": {"claude"}, "effort": {"low"}, "max_turns": {"41"}, "max_output_tokens": {"4096"}})
	if code != 303 {
		t.Fatalf("save without the matrix: %d %s", code, body)
	}
	s.pool.QueryRow(context.Background(), `SELECT av.permissions::text FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name='engineer'`).Scan(&got)
	if json.Unmarshal([]byte(got), &p); !p.Rw("description") || !p.Grades() || !p.Actions["ask_owner"] {
		t.Fatalf("a save with no matrix keys must keep the rights: %s", got)
	}
	s.post(boss, "/agents/engineer/config", url.Values{"provider": {"anthropic-max"}, "model": {"claude-haiku-4-5"}, "harness": {"claude"}, "effort": {"low"}, "max_turns": {"41"}, "max_output_tokens": {"4096"}, "action.ask_owner": {"off"}})
	s.pool.QueryRow(context.Background(), `SELECT av.permissions::text FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name='engineer'`).Scan(&got)
	if json.Unmarshal([]byte(got), &p); p.Actions["ask_owner"] || !p.Actions["file_decision"] || !p.Rw("description") {
		t.Fatalf("only the key that was present changes: %s", got)
	}
}

// One class per credential (design v3 M3 §3.1), held at a tool server's save: a server keeps the credential it already holds, so the seeded deputy_tools saves with its managed
// token unchanged; a managed one (or a secret file) newly named on a server is refused in words, nothing written.
func TestAnMCPSaveKeepsAHeldManagedCredentialButRefusesANewOne(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	var u string
	if err := s.pool.QueryRow(context.Background(), `SELECT m.url FROM ao.mcp_servers m JOIN ao.secret_refs r ON r.id=m.rw_secret_ref_id WHERE m.name='deputy_tools' AND r.name='deputy-tools-token' AND r.kind='managed'`).Scan(&u); err != nil {
		t.Fatalf("the seed's deputy_tools with its managed token: %v", err)
	}
	if code, b := s.post(boss, "/integrations/tools", url.Values{"name": {"deputy_tools"}, "transport": {"http"}, "url": {u}, "sign_in": {"fixed"}, "cred": {"deputy-tools-token"}}); code != 303 {
		t.Fatalf("a save of deputy_tools with the token it holds: %d %s", code, b)
	}
	if s.count(`SELECT count(*) FROM ao.mcp_servers m JOIN ao.agents a ON a.id=m.agent_id WHERE m.name='deputy_tools' AND m.project_id IS NULL`) != 1 {
		t.Fatal("deputy_tools stays the agent's own and global")
	}
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO ao.secret_refs(name,bao_path,bao_field,kind) VALUES ('demo-file','projects/demo/file','value','file')`); err != nil {
		t.Fatal(err)
	}
	for _, sec := range []string{"deputy-tools-token", "demo-file"} {
		code, b := s.post(boss, "/integrations/tools", url.Values{"new": {"1"}, "name": {"newsrv"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "scope": {"demo"}, "sign_in": {"fixed"}, "cred": {sec}})
		if code != 422 || s.count(`SELECT count(*) FROM ao.mcp_servers WHERE name='newsrv'`) != 0 {
			t.Errorf("a new server naming %s: %d %s", sec, code, b)
		}
	}
}

// v3 M3 §4.6: the harness box says who proved a tree (the release's CI, the day) and, for a proof of other bytes, both hashes and that agents cannot use it.
func TestTheHarnessBoxSaysWhichReleaseProvedATree(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	mk := func(name string) (string, string) {
		d := t.TempDir()
		os.WriteFile(filepath.Join(d, "run"), []byte("#!/bin/sh\n# "+name+"\n"), 0o755)
		os.WriteFile(filepath.Join(d, "manifest.json"), []byte(`{"name":"`+name+`","version":"9","auth":["none"]}`), 0o644)
		sha, _ := seed.TreeSHA256(d)
		return d, sha
	}
	good, gsha := mk("proved")
	bad, _ := mk("differs")
	ps := []seed.Proof{{Name: "proved", Version: "9", TreeSHA256: gsha, Result: seed.ProofPass, Release: "2.0.24", RanAt: "2026-11-20T08:00:00Z", Suite: "ci/harness-contract/run.sh"},
		{Name: "differs", Version: "9", TreeSHA256: strings.Repeat("c3d4", 16), Result: seed.ProofPass, Release: "2.0.24"}}
	for _, d := range []string{good, bad} {
		if _, err := seed.InstallHarnessProof(ctx, s.pool, d, false, true, ps); err != nil {
			t.Fatal(err)
		}
	}
	code, body := s.get(s.client("boss"), "/setup")
	if code != 200 {
		t.Fatalf("/setup: %d", code)
	}
	if !strings.Contains(body, "proven by release 2.0.24&#39;s CI, 2026-11-20") && !strings.Contains(body, "proven by release 2.0.24's CI, 2026-11-20") {
		t.Error("the proven tree does not say which release's CI proved it")
	}
	if !strings.Contains(body, "This tree differs from the one the release proved") || !strings.Contains(body, "expected c3d4c3d4c3d4") {
		t.Error("the tree that differs from its proof is not said, with the expected hash")
	}
}

// b4 / c5 (real runs 2 and 3): picking a provider in the agent config moves the harness to the one the provider's sign-in works with, and keeps the one already picked when it works too. One save per agent stays.
func TestPickingAProviderPreselectsItsHarness(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	selected := func(frag string) string {
		sel := regexp.MustCompile(`(?s)<select[^>]*id="harness".*?</select>`).FindString(frag)
		m := regexp.MustCompile(`<option value="([^"]*)" selected`).FindStringSubmatch(sel)
		if m == nil {
			t.Fatalf("no harness is selected in the fragment:\n%s", frag)
		}
		return m[1]
	}
	for _, c := range []struct{ provider, was, want string }{{"anthropic-max", "pi", "claude"}, {"openrouter", "claude", "pi"}, {"openrouter", "pi", "pi"}} {
		code, frag := s.get(boss, "/agents/engineer/config/models?provider="+c.provider+"&harness="+c.was)
		if code != 200 || selected(frag) != c.want {
			t.Errorf("provider %s with harness %s: selected %q, want %q (%d)", c.provider, c.was, selected(frag), c.want, code)
		}
	}
}
