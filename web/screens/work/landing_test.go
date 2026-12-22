package work

import (
	"agent_orchestrator/web/webtest"
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/web/core"
)

// Journey 1.5: until setup is finished the landing page is a short "Set up Paranoia" list that links to the setup pages in order, each item done or not done from the real state.
// Once all is done the Board shows as normal (a redirect to the project's board).
func TestLandingShowsTheSetupListUntilSetupIsDone(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	get := func(path string) (int, string, string) {
		resp, err := c.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header.Get("Location")
	}
	code, page, _ := get("/board")
	if code != 200 || !strings.Contains(page, "Set up Paranoia") {
		t.Fatalf("setup is not done: the landing page lists the steps: %d\n%s", code, page)
	}
	order := []string{"/integrations/providers", "/integrations/code-hosts", "/integrations/skills", "/integrations/tools", "/integrations/credentials", "/projects/new"}
	at := 0
	for _, href := range order {
		i := strings.Index(page[at:], `href="`+href+`"`)
		if i < 0 {
			t.Fatalf("the list lacks %s after position %d (the order is provider, code host, skills, tools, credentials, project)", href, at)
		}
		at += i
	}
	if n := len(regexp.MustCompile(`<li data-step=`).FindAllString(page, -1)); n != 6 {
		t.Fatalf("%d items", n)
	}
	if !strings.Contains(page, `data-step="project" class="is-done"`) || strings.Contains(page, `data-step="provider" class="is-done"`) {
		t.Fatal("the demo project makes the project item done; no provider has passed a check")
	}
	for _, q := range []string{
		`INSERT INTO ao.providers(name,wire,base_url,auth,enabled,last_test_ok) VALUES ('p','openai','http://x','none',true,true)`,
		`INSERT INTO ao.code_hosts(name,module,web_url,api_url,host_config,last_check_ok) VALUES ('h','forgejo','http://x','http://x/api','{"url_key":"u","repo_key":"r","token_env":"T"}',true)`,
		`UPDATE ao.skill_sources SET last_fetch_ok=true`,
		`INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy,last_check_ok) VALUES ('s','http','http://x','no_writes',true)`,
		`INSERT INTO ao.secret_refs(name,bao_path,kind) VALUES ('c','secret/c','tool')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(q, err)
		}
	}
	var local int
	pool.QueryRow(context.Background(), `SELECT count(*) FROM ao.skill_sources`).Scan(&local)
	if local == 0 {
		pool.Exec(ctx, `INSERT INTO ao.skill_sources(name,kind) VALUES ('local','local')`)
		pool.Exec(ctx, `UPDATE ao.skill_sources SET last_fetch_ok=true`)
	}
	code, _, loc := get("/board")
	if code != 303 || !strings.HasPrefix(loc, "/board/") {
		t.Fatalf("setup is done: the Board shows as normal: %d %q", code, loc)
	}
}

// The setup list is the owner's. Another role gets the normal board (here: no project yet says so), and the list's crumb is not "Board".
func TestLandingSetupListIsForOwnersOnly(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	page := func(c *http.Client) (int, string, string) {
		resp, err := c.Get(base + "/board")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header.Get("Location")
	}
	_, own, _ := page(c)
	if !strings.Contains(own, "Set up Paranoia") || regexp.MustCompile(`class="[^"]*cur[^"]*"[^>]*>Board<`).MatchString(own) {
		t.Fatalf("the owner's setup list sits under a Board crumb or is missing:\n%s", own)
	}
	hash, _ := core.HashPassword("a long enough password")
	var id int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','mia') RETURNING id`).Scan(&id)
	pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,'mia','mia','member',$2)`, id, hash)
	jar, _ := cookiejar.New(nil)
	mc := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if r, err := webtest.PostForm(mc, base+"/login", url.Values{"login": {"mia"}, "password": {"a long enough password"}}); err != nil || r.StatusCode != 303 {
		t.Fatalf("member login: %v %v", r, err)
	}
	if code, mem, loc := page(mc); code != 303 || !strings.HasPrefix(loc, "/board/") || strings.Contains(mem, "Set up Paranoia") {
		t.Fatalf("a member gets the normal board, not the owner's setup list: %d %q\n%s", code, loc, mem)
	}
}

// Bundle U item 5: on the landing list the steps nothing asks for read Optional, not Not done.
func TestLandingReadsTheStepsNothingAsksForAsOptional(t *testing.T) {
	_, _, c, base := waitsWorld(t)
	resp, err := c.Get(base + "/board")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	page := string(b)
	for _, k := range []string{"skills", "credentials"} {
		i := strings.Index(page, `data-step="`+k+`"`)
		if i < 0 || !strings.Contains(page[i:min(len(page), i+300)], "data-optional") {
			t.Errorf("the %s step does not read Optional:\n%s", k, page)
		}
	}
}
