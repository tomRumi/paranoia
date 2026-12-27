package runs_test

import (
	"agent_orchestrator/web/webtest"
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/runs"
)

// R46 item 1: the run page lists what the agent had in its context, in load order: what AO gave it (the parts of role.md with their editors, ready.md and history.md, the skills it
// mounted with their size at the run's commit), what the harness loaded by itself (its start line), and the md and skill files the agent read (its read tool calls, once each), with the
// Forgejo link of a /work file for a project kept in Forgejo. A tool call that is not a read, or a read of a file that is not md nor a skill's, is not a source.
func TestTheRunPageListsTheContextSourcesInLoadOrder(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	hash, _ := core.HashPassword("a long enough password")
	var uid int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id`).Scan(&uid)
	pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,'boss','boss','owner',$2)`, uid, hash)
	run, _, err := dbtest.InsertRun(ctx, pool, "run-ctx-1", "rw", "", 901)
	if err != nil {
		t.Fatal(err)
	}
	commit, commit2 := strings.Repeat("c", 40), strings.Repeat("d", 40)
	for _, q := range []string{
		`UPDATE ao.agent_versions SET skills='{alpha,team/beta}' WHERE id=(SELECT agent_version_id FROM ao.runs WHERE run_key='run-ctx-1')`,
		`UPDATE ao.runs SET skills_commit='` + commit + `', skill_commits='{"local":"` + commit + `","team":"` + commit2 + `"}' WHERE run_key='run-ctx-1'`,
		`UPDATE ao.projects SET connector='forgejo', connector_config='{"repo":"org/demo"}' WHERE slug='demo'`,
		`INSERT INTO ao.settings(key,value) VALUES ('forgejo_url','"https://forge.example:3443/"') ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	pool.Exec(ctx, `INSERT INTO ao.log_lines(run_id,seq,kind,text) VALUES ($1,1,'sys','harness auto-load: /work/CLAUDE.md (812 bytes); /state/home/.claude/CLAUDE.md (40 bytes)'),
		($1,2,'tool','Read {"file_path":"/skills/alpha/SKILL.md"}'), ($1,3,'tool','read {"path":"/work/docs/plan.md"}'), ($1,4,'tool','Read {"file_path":"/work/main.go"}'),
		($1,5,'tool','Bash {"command":"cat /work/x.md"}'), ($1,6,'tool','Read {"file_path":"/skills/alpha/SKILL.md"}'), ($1,7,'tool','helper: read {"path":"/work/docs/helper.md"}')`, run)
	runDir, exp := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(runDir, "run-ctx-1", "inbox"), 0o755)
	os.WriteFile(filepath.Join(runDir, "run-ctx-1", "inbox", "ready.md"), []byte("ready"), 0o644)
	os.WriteFile(filepath.Join(runDir, "run-ctx-1", "inbox", "history.md"), []byte("hist"), 0o644)
	os.MkdirAll(filepath.Join(exp, commit, "alpha"), 0o755)
	os.WriteFile(filepath.Join(exp, commit, "alpha", "SKILL.md"), []byte(strings.Repeat("s", 2048)), 0o644)
	os.MkdirAll(filepath.Join(exp, "team", commit2, "beta"), 0o755) // a git source's export is <root>/<source>/<commit>/, its skill mounted at /skills/beta
	os.WriteFile(filepath.Join(exp, "team", commit2, "beta", "SKILL.md"), []byte(strings.Repeat("b", 1024)), 0o644)
	srv := core.New(pool, 1)
	runs.Register(runs.Deps{Core: srv, DB: pool, RunDir: runDir, SkillsExport: exp})
	s := &site{cl: &cleaner{}}
	s.srv = newServer(t, srv)
	s.c = login(t, s.srv.URL)
	s.run = run
	code, page := s.get(t, idPath(s, ""))
	if code != 200 {
		t.Fatalf("page: %d", code)
	}
	i := strings.Index(page, `id="context-sources"`)
	if i < 0 {
		t.Fatalf("no context sources box:\n%s", page)
	}
	box := page[i : i+strings.Index(page[i:], `<div class="card" id="run-log-card">`)]
	order := []string{"/config/role.md · Agent instructions (engineer)", "/inbox/ready.md", "/inbox/history.md", "/skills/alpha/SKILL.md", "/skills/beta/SKILL.md", "/work/CLAUDE.md", "/state/home/.claude/CLAUDE.md", "/work/docs/plan.md", "/work/docs/helper.md"}
	at := 0
	for _, p := range order {
		j := strings.Index(box[at:], p)
		if j < 0 {
			t.Fatalf("%s is missing or out of order:\n%s", p, box)
		}
		at += j
	}
	for _, want := range []string{`href="/agents/engineer/instructions"`, `href="/skills/alpha"`, "2.0 KB", "1.0 KB", "mounted from source team at commit " + commit2[:12], `href="/integrations/skills/team"`, "812 B", `href="https://forge.example:3443/org/demo/src/branch/card/`, `/docs/plan.md"`, `data-source="agent-read"`, `data-source="harness"`} {
		if !strings.Contains(box, want) {
			t.Errorf("the box lacks %s:\n%s", want, box)
		}
	}
	for _, not := range []string{"/work/main.go", "/work/x.md"} {
		if strings.Contains(box, not) {
			t.Errorf("%s is not a source:\n%s", not, box)
		}
	}
	if n := strings.Count(box, `data-source="agent-read"`); n != 3 {
		t.Errorf("each file the agent read is listed once (alpha's SKILL.md read twice, plan.md once, a helper's file once): %d", n)
	}
	// on a code host the link follows the host (its web address and its module's page rule), not the setting forgejo_url (design v3 M3 §2.2)
	for _, q := range []string{
		`INSERT INTO ao.code_hosts(name,module,web_url,api_url,host_config) VALUES ('hub','github','https://hub.example.test','https://hub.example.test/api/v3',
			'{"url_key":"api_url","repo_key":"repo","token_env":"GITHUB_TOKEN","title":"GitHub","browse_path":"/{repo}/blob/{branch}/{path}"}')`,
		`UPDATE ao.projects SET code_host_id=(SELECT id FROM ao.code_hosts WHERE name='hub'), repo='acme/demo', connector='github' WHERE slug='demo'`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if _, page := s.get(t, idPath(s, "")); !strings.Contains(page, `href="https://hub.example.test/acme/demo/blob/card/`) || !strings.Contains(page, ">GitHub<") || strings.Contains(page, "forge.example") {
		t.Errorf("a project on a code host links its files to the host's pages:\n%s", page)
	}
}

func newServer(t *testing.T, srv *core.Server) *httptest.Server {
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func login(t *testing.T, base string) *http.Client {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := webtest.PostForm(c, base+"/login", url.Values{"login": {"boss"}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v %v", resp, err)
	}
	return c
}
