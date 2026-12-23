package web_test

import (
	"agent_orchestrator/web/webtest"
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	pkgchat "agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/seed"
	envsvc "agent_orchestrator/pkg/service/environment"
	svc "agent_orchestrator/pkg/service/integrations"
	wfsvc "agent_orchestrator/pkg/service/workflows"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/pkg/wfbind"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/chat"
	envscreen "agent_orchestrator/web/screens/environment"
	"agent_orchestrator/web/screens/health"
	"agent_orchestrator/web/screens/integrations"
	memscreen "agent_orchestrator/web/screens/memory"
	"agent_orchestrator/web/screens/projects"
	"agent_orchestrator/web/screens/runs"
	"agent_orchestrator/web/screens/setup"
	"agent_orchestrator/web/screens/work"
	"agent_orchestrator/web/screens/workflows"
)

func navServer(t *testing.T) *httptest.Server {
	t.Helper()
	ts, _ := navServerDB(t)
	return ts
}

func navServerDB(t *testing.T) (*httptest.Server, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../seed", seed.Options{ProjectsDir: "../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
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
	env := core.Env{Core: srv, DB: pool, RunDir: t.TempDir()}
	cards := &store.Cards{DB: pool}
	work.Register(work.Deps{Core: srv, DB: pool, Cards: cards})
	runs.Register(runs.Deps{Core: srv, DB: pool, RunDir: t.TempDir()})
	setup.Register(setup.Deps{Core: srv, DB: pool})
	projects.Register(projects.Deps{Core: srv, DB: pool})
	memscreen.Register(memscreen.Deps{Core: srv, DB: pool})
	health.Register(env)
	chat.Register(env, chat.Deps{Chats: &pkgchat.Chats{R: &pkgchat.Runner{DB: pool}}, Checks: &deputy.Checks{DB: pool}})
	wfb := wfbind.Binder{DB: pool}
	workflows.Register(workflows.Deps{Core: srv, Svc: &wfsvc.Service{UoW: wfb.Unit(), Ask: wfb}})
	uow := store.UnitOfWork{DB: pool}
	creds := &svc.Credentials{UoW: uow}
	integrations.Register(integrations.Deps{Core: srv, Credentials: creds, Providers: &svc.Providers{UoW: uow}, ToolServers: &svc.ToolServers{UoW: uow},
		SkillSources: &svc.SkillSources{UoW: uow, Credentials: creds}, CodeHosts: &svc.CodeHosts{UoW: uow}})
	tools := &svc.ToolServers{UoW: uow}
	envscreen.Register(envscreen.Deps{Core: srv, Env: &envsvc.Service{UoW: uow, Credentials: creds, ToolServers: tools}}) // Defaults for new projects opens the template's page
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, pool
}

// The sidebar holds no label without a working target: with every screen registered as cmd/ao registers them, each link of the rendered nav answers 200 for the owner and for a member,
// and no entry is a disabled label.
func TestEveryNavLinkAnswers(t *testing.T) {
	ts := navServer(t)
	for _, who := range []string{"boss", "guest"} {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {who}, "password": {"a long enough password"}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		get := func(p string) (int, string) {
			resp, err := c.Get(ts.URL + p)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, string(b)
		}
		code, page := get("/board")
		if code != 200 {
			t.Fatalf("%s: /board %d", who, code)
		}
		if strings.Contains(page, `class="ni off"`) {
			t.Errorf("%s: the shell still holds a disabled label", who)
		}
		links := regexp.MustCompile(`<a class="ni[^"]*" href="([^"]+)" data-nav="([^"]+)"`).FindAllStringSubmatch(page, -1)
		seen := map[string]bool{}
		for _, m := range links {
			if seen[m[2]] {
				t.Errorf("%s: nav shows %s twice", who, m[2])
			}
			seen[m[2]] = true
			p := strings.SplitN(m[1], "#", 2)[0]
			if code, _ := get(p); code != 200 {
				t.Errorf("%s: nav %q links to %s, which answers %d", who, m[2], m[1], code)
			}
		}
		for _, k := range []string{"inbox", "decisions", "board", "projects", "setup", "agents", "environments", "memory", "runs", "health", "chat", "workflows", "settings", "providers", "code-hosts", "skill-sources", "tool-servers"} {
			if !seen[k] {
				t.Errorf("%s: nav lacks %s (have %v)", who, k, seen)
			}
		}
		if seen["credentials"] != (who == "boss") { // the credentials are the owner's (LiveOwner)
			t.Errorf("%s: nav shows credentials %v", who, seen["credentials"])
		}
		for _, k := range []string{"schedules", "activity"} {
			if seen[k] {
				t.Errorf("%s: nav shows %s, which has no screen", who, k)
			}
		}
	}
}

// The sidebar marks the item of the page's own route: every link of the nav, followed, lands on a page whose one marked item is that link's item (Agents on its own page, not Setup), and so do
// the pages under it. One rule (core navOn), checked over every item and a page below each.
func TestTheMarkedNavItemIsTheOneOfTheRoute(t *testing.T) {
	ts := navServer(t)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	if resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {"boss"}, "password": {"a long enough password"}}); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	page := func(p string) string {
		resp, err := c.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("GET %s answers %d", p, resp.StatusCode)
		}
		return string(b)
	}
	marked := func(p string) []string {
		var on []string
		for _, m := range regexp.MustCompile(`<a class="ni on" href="[^"]+" data-nav="([^"]+)"`).FindAllStringSubmatch(page(p), -1) {
			on = append(on, m[1])
		}
		return on
	}
	links := regexp.MustCompile(`<a class="ni[^"]*" href="([^"]+)" data-nav="([^"]+)"`).FindAllStringSubmatch(page("/board"), -1)
	if len(links) < 10 {
		t.Fatalf("the nav has only %d links", len(links))
	}
	for _, m := range links {
		p := strings.SplitN(m[1], "#", 2)[0]
		if on := marked(p); len(on) != 1 || on[0] != m[2] {
			t.Errorf("the nav item %q links to %s, whose page marks %v", m[2], m[1], on)
		}
	}
	for p, want := range map[string]string{"/agents/common": "agents", "/projects/demo/settings": "projects", "/integrations/skills/local": "skill-sources"} {
		resp, err := c.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if m := regexp.MustCompile(`<a class="ni on" href="[^"]+" data-nav="([^"]+)"`).FindStringSubmatch(string(b)); m == nil || m[1] != want {
			t.Errorf("%s (%d) marks %v, want %s", p, resp.StatusCode, m, want)
		}
	}
}

// The chat routes end to end: the picker lists every agent, /chat/{agent} without a session is an empty chat that stores nothing (a session starts with its
// first message), with sessions it opens the newest, a session of one agent is not reachable under another agent's name, and a member is refused.
func TestChatSessionsRoutes(t *testing.T) {
	ts, pool := navServerDB(t)
	login := func(user string) *http.Client {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {user}, "password": {"a long enough password"}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return c
	}
	get := func(c *http.Client, p string) (int, string) {
		resp, err := c.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	boss := login("boss")
	if code, body := get(boss, "/chat"); code != 200 || !strings.Contains(body, `href="/chat/engineer"`) || !strings.Contains(body, `href="/chat/deputy-owner"`) {
		t.Fatalf("picker %d:\n%s", code, body)
	}
	stored := func() (n int) {
		pool.QueryRow(context.Background(), `SELECT count(*) FROM ao.chats`).Scan(&n)
		return n
	}
	for _, p := range []string{"/chat/engineer", "/chat/engineer/new"} {
		if code, body := get(boss, p); code != 200 || !strings.Contains(body, `href="/chat/deputy-owner"`) || !strings.Contains(body, `id="new-session"`) || !strings.Contains(body, `hx-post="/chat/engineer/new"`) {
			t.Fatalf("%s %d:\n%s", p, code, body)
		}
	}
	if n := stored(); n != 0 {
		t.Errorf("opening the chat stored %d sessions", n)
	}
	var ids [2]string
	for i := range ids {
		var id int64
		if err := pool.QueryRow(context.Background(), `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, u.id FROM ao.agents a, ao.users u WHERE a.name='engineer' AND u.login='boss' RETURNING id`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[i] = strconv.FormatInt(id, 10)
	}
	loc := "/chat/engineer/" + ids[1]
	if code, body := get(boss, loc); code != 200 || !strings.Contains(body, `href="/chat/engineer/`+ids[0]+`"`) {
		t.Errorf("the second session's page %d lacks the first in the list:\n%s", code, body)
	}
	if code, _ := get(boss, "/chat/deputy-owner"+loc[len("/chat/engineer"):]); code != 404 {
		t.Errorf("an engineer session under the deputy-owner: %d", code)
	}
	if code, _ := get(boss, "/chat/engineer/999999"); code != 404 {
		t.Errorf("a chat that does not exist: %d", code)
	}
	if code, _ := get(boss, "/chat/nobody"); code != 404 {
		t.Errorf("an agent that does not exist: %d", code)
	}
	if code, _ := get(login("guest"), "/chat/engineer"); code != 403 {
		t.Errorf("a member: %d", code)
	}
}
