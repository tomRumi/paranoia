package integrations_test

import (
	"context"
	"html"
	"net/url"
	"strings"
	"sync"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
)

// checker is the broker's check as the service sees it: it records what it was asked and offers two tools, or says a problem.
type checker struct {
	mu      sync.Mutex
	asked   []string
	problem string
	err     error // the broker did not answer
}

func (c *checker) CheckServer(_ context.Context, server, project string) ([]string, string, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, server+"@"+project)
	if c.err != nil {
		return nil, "", "", c.err
	}
	if c.problem != "" {
		return nil, "", c.problem, nil
	}
	return []string{"navigate", "click"}, "", "", nil
}

// never is a never list of one host.
type never struct{ host string }

func (n never) NeverHit(_ context.Context, host string) (string, bool, error) {
	return n.host, host == n.host, nil
}

func (s *site) declare(t *testing.T, name, scope string, class domain.CredentialClass, fields ...string) {
	t.Helper()
	if _, err := s.creds.Declare(context.Background(), 1, domain.NewCredential{Name: name, Scope: domain.Scope{Project: scope}, Class: class, Fields: fields}, nil); err != nil {
		t.Fatal(err)
	}
}

func row(page, name string) string {
	i := strings.Index(page, `data-tool-server="`+name+`"`)
	if i < 0 {
		return ""
	}
	j := strings.Index(page[i+1:], `data-tool-server="`) // the next server's row, or the end of the page
	if j < 0 {
		return page[i:]
	}
	return page[i : i+1+j]
}

// The owner adds an HTTP server with a credential from the picker and a server started inside the run, edits and checks them, all at one place; a member reads the list
// without credential names and changes nothing.
func TestToolServersAddEditCheckAtOnePlace(t *testing.T) {
	s := newSite(t)
	boss, guest := s.login(t, "boss"), s.login(t, "guest")
	s.declare(t, "notes-token", "", domain.ClassTool, "value")
	s.declare(t, "gh", "demo", domain.ClassFile, "value")
	page := s.get(t, boss, "/integrations/tools/new")
	if !strings.Contains(page, `<option value="credentials/notes-token/value">`) || strings.Contains(page, "projects/demo/gh/value") {
		t.Fatalf("the sign-in picker offers tool credentials only:\n%s", page)
	}
	code, _, loc := s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"notes"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"},
		"sign_in": {"fixed"}, "cred": {"credentials/notes-token/value"}, "tools": {"recall\r\nlearn"}, "note": {"the notes"}}, true)
	if code != 303 || loc != "/integrations/tools/notes?done=added" {
		t.Fatalf("add: %d %s", code, loc)
	}
	if len(s.chk.asked) != 1 || s.chk.asked[0] != "notes@" {
		t.Fatalf("the save checks the server once, as a run of no project would: %v", s.chk.asked)
	}
	code, _, _ = s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"browser"}, "transport": {"stdio"}, "command": {"npx\r\n@playwright/mcp\r\n--headless"}, "scope": {"demo"}}, true)
	if code != 303 {
		t.Fatalf("add a stdio server: %d", code)
	}
	list := s.get(t, boss, "/integrations/tools")
	if r := row(list, "notes"); !strings.Contains(r, "credential notes-token") || strings.Contains(r, "credentials/notes-token") || !strings.Contains(r, "All projects") || !strings.Contains(r, "HTTP") {
		t.Fatalf("the notes row: %s", r)
	}
	if r := row(list, "browser"); !strings.Contains(r, "npx @playwright/mcp --headless") || !strings.Contains(r, "Only demo") || !strings.Contains(r, "Started inside the run") {
		t.Fatalf("the browser row: %s", r)
	}
	// the seen tools are classed on the server's page
	edit := s.get(t, boss, "/integrations/tools/browser")
	if !strings.Contains(edit, "npx\n@playwright/mcp\n--headless") || !strings.Contains(edit, `id="t-kind-stdio" checked disabled`) {
		t.Fatalf("the stdio server's page:\n%s", edit)
	}
	code, body, _ := s.send(t, boss, "POST", "/integrations/tools", url.Values{"name": {"browser"}, "transport": {"stdio"}, "command": {"npx\n@playwright/mcp"}, "scope": {"demo"}, "note": {"a browser"}}, true)
	if code != 303 {
		t.Fatalf("edit the stdio server: %d %s", code, body)
	}
	if b := server(t, s, "browser"); strings.Join(b.Command, " ") != "npx @playwright/mcp" || b.Note != "a browser" || b.Scope.Project != "demo" {
		t.Fatalf("the stdio server is edited: %+v", b)
	}
	// Check: HTTP asks the broker and keeps the outcome; stdio says which images carry it
	code, _, loc = s.send(t, boss, "POST", "/integrations/tools/check", url.Values{"name": {"notes"}}, true)
	if body = s.get(t, boss, loc); code != 303 || !strings.Contains(body, "offers 2 tools (navigate, click)") {
		t.Fatalf("check notes: %d %s", code, body)
	}
	code, _, loc = s.send(t, boss, "POST", "/integrations/tools/check", url.Values{"name": {"browser"}}, true)
	if body = s.get(t, boss, loc); code != 303 || !strings.Contains(html.UnescapeString(body), "No environment's image carries it yet") || !strings.Contains(body, "Not by: template, demo, other") {
		t.Fatalf("check browser: %d %s", code, body)
	}
	// a member: reads the list without credential names; no form, no change
	if list := s.get(t, guest, "/integrations/tools"); strings.Contains(list, "notes-token") || !strings.Contains(row(list, "notes"), "token (a credential)") || strings.Contains(list, `id="tool-add"`) {
		t.Fatalf("a member's list:\n%s", list)
	}
	if code, _, _ := s.send(t, guest, "GET", "/integrations/tools/new", nil, false); code != 403 {
		t.Fatalf("a member opens the add form: %d", code)
	}
	if code, _, _ := s.send(t, guest, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"x"}, "transport": {"stdio"}, "command": {"x"}}, true); code != 403 {
		t.Fatalf("a member adds: %d", code)
	}
	if code, _, _ := s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"y"}, "transport": {"stdio"}, "command": {"y"}}, false); code != 403 {
		t.Fatalf("a post from another site: %d", code)
	}
}

// What cannot be saved is refused in words with nothing written, and the form keeps what was typed.
func TestToolServersRefuseInWords(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.declare(t, "site-pw", "demo", domain.ClassTool, "value")
	for _, c := range []struct {
		form url.Values
		say  string
	}{
		{url.Values{"url": {"ftp://x"}}, "http://"},
		{url.Values{"url": {"https://www.real-site.example/mcp"}}, "never list"},
		{url.Values{"url": {"http://127.0.0.1:1/mcp"}, "sign_in": {"fixed"}, "cred": {"projects/demo/site-pw/value"}}, "belongs to project"},
		{url.Values{"url": {"http://127.0.0.1:1/mcp"}, "sign_in": {"fixed"}}, "needs the credential"},
		{url.Values{"transport": {"stdio"}}, "needs its command"},
		{url.Values{"url": {"http://127.0.0.1:1/mcp"}, "scope": {"demo"}, "all_runs": {"on"}}, "All projects"},
	} {
		f := url.Values{"new": {"1"}, "name": {"site"}, "transport": {"http"}, "sign_in": {"none"}}
		for k, v := range c.form {
			f[k] = v
		}
		code, body, _ := s.send(t, boss, "POST", "/integrations/tools", f, true)
		if code != 422 || !strings.Contains(html.UnescapeString(body), c.say) || exists(t, s, "site") {
			t.Errorf("%v: %d, want 422 saying %q", c.form, code, c.say)
		}
		if f.Get("url") != "" && !strings.Contains(body, `value="`+html.EscapeString(f.Get("url"))+`"`) {
			t.Errorf("%v: the form lost what was typed", c.form)
		}
	}
	f := url.Values{"new": {"1"}, "name": {"site"}, "transport": {"http"}, "url": {"http://127.0.0.1:1/mcp"}, "scope": {"demo"}, "sign_in": {"fixed"}, "cred": {"projects/demo/site-pw/value"}}
	if code, body, _ := s.send(t, boss, "POST", "/integrations/tools", f, true); code != 303 {
		t.Fatalf("control: demo's own server with demo's credential: %d %s", code, body)
	}
	if code, body, _ := s.send(t, boss, "POST", "/integrations/tools", f, true); code != 422 || !strings.Contains(body, "exists already") {
		t.Fatalf("an add over an existing name: %d", code)
	}
}

// Remove releases the environment that lists the server (a next version without it, its link in the dialog), then the server goes, with its history row.
func TestToolServersRemove(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	if code, _, _ := s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"site"}, "transport": {"http"}, "url": {"http://127.0.0.1:1/mcp"}}, true); code != 303 {
		t.Fatal("add")
	}
	s.lists("demo", "site")
	if r := row(s.get(t, boss, "/integrations/tools"), "site"); !strings.Contains(r, `href="/projects/demo/container"`) {
		t.Fatalf("the list says the environment uses it: %s", r)
	}
	_, dlg, _ := s.send(t, boss, "GET", "/integrations/remove?kind=tool_server&name=site", nil, true)
	if !strings.Contains(dlg, `href="/projects/demo/container"`) || !strings.Contains(dlg, "will be released") || strings.Contains(dlg, "disabled") {
		t.Fatalf("the dialog of a server an environment lists: %s", dlg)
	}
	if code, _, loc := s.send(t, boss, "POST", "/integrations/tools/remove", url.Values{"name": {"site"}}, true); code != 303 || loc != "/integrations/tools?done=removed" {
		t.Fatalf("remove: %d %s", code, loc)
	}
	if h, _ := s.uow.Read().History().Recent(context.Background(), 1); exists(t, s, "site") || len(h) != 1 || h[0].Action != "toolserver.removed" {
		t.Fatalf("the server is gone, with its history row: %+v", h)
	}
	if r := row(s.get(t, boss, "/integrations/tools"), "site"); r != "" {
		t.Fatalf("a removed server is still listed: %s", r)
	}
}

func server(t *testing.T, s *site, name string) domain.ToolServer {
	t.Helper()
	x, err := s.uow.Read().ToolServers().Get(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func exists(t *testing.T, s *site, name string) bool {
	_, err := s.uow.Read().ToolServers().Get(context.Background(), name)
	return err == nil
}

// The box's browser tests (ci/pw/t_mcpform.js, t_mcptools.js, t_mcpcheck.js) drive these ids: the add form's fields, the sign-in lists by credential name, the seen tools' class
// selects on the server's page, the check's words. They are held here, where the pages render, so a renamed id is red off the box too.
func TestToolServerPagesCarryTheIdsTheBrowserTestsDrive(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.declare(t, "site-login", "demo", domain.ClassTool, "username", "password")
	page := s.get(t, boss, "/integrations/tools/new")
	for _, id := range []string{`id="tool-form"`, `id="t-name"`, `id="t-kind-http"`, `id="t-kind-stdio"`, `id="t-url"`, `id="t-command"`, `id="t-scope"`, `<option value="demo">`, `id="t-signin"`, `<option value="basic"`, `<option value="fixed"`,
		`id="t-cred"`, `id="t-user"`, `<option value="projects/demo/site-login/password">`, `<option value="projects/demo/site-login/username">`, `id="t-save"`} {
		if !strings.Contains(page, id) {
			t.Errorf("the add form lacks %s", id)
		}
	}
	code, _, loc := s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"sitepw"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "scope": {"demo"},
		"sign_in": {"basic"}, "cred": {"projects/demo/site-login/password"}, "user": {"projects/demo/site-login/username"}}, true)
	if code != 303 || loc != "/integrations/tools/sitepw?done=added" {
		t.Fatalf("add: %d %s", code, loc)
	}
	s.seen("sitepw", "get_page", "update_page")
	page = s.get(t, boss, "/integrations/tools/sitepw")
	for _, id := range []string{`<option value="basic" selected>`, `<option value="projects/demo/site-login/password" selected>`, `<option value="projects/demo/site-login/username" selected>`,
		`id="t-seen"`, `data-seen="get_page"><label class="mono grow" for="t-cls-get_page">get_page</label>`, `name="class.get_page"`, `<option value="write" selected>`, `id="t-check"`, `id="t-save"`} {
		if !strings.Contains(page, id) {
			t.Errorf("the server's page lacks %s", id)
		}
	}
	code, _, loc = s.send(t, boss, "POST", "/integrations/tools", url.Values{"name": {"sitepw"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "scope": {"demo"},
		"sign_in": {"basic"}, "cred": {"projects/demo/site-login/password"}, "user": {"projects/demo/site-login/username"}, "class.get_page": {"read"}, "class.update_page": {"write"}}, true)
	if code != 303 || loc != "/integrations/tools/sitepw?done=saved" {
		t.Fatalf("save the classes: %d %s", code, loc)
	}
	if g := server(t, s, "sitepw"); g.Classes["get_page"] != "read" || g.Classes["update_page"] != "write" {
		t.Fatalf("classes: %v", g.Classes)
	}
	_, _, loc = s.send(t, boss, "POST", "/integrations/tools/check", url.Values{"name": {"sitepw"}}, true)
	if body := s.get(t, boss, loc); !strings.Contains(body, `id="tool-check"`) || !strings.Contains(body, "sitepw offers 2 tools") {
		t.Fatalf("the check's words:\n%s", body)
	}
}

// Slice 9B, GUI first: the owner adds the broker's SSH server and an OAuth refresh sign-in on the form, with the credential's one named field; the list says what they are in words and a member
// sees no credential names; the SSH server's page has no address (the kind has one of its own).
func TestTheOwnerAddsTheSSHServerAndAnOAuthSignInOnTheForm(t *testing.T) {
	s := newSite(t)
	boss, guest := s.login(t, "boss"), s.login(t, "guest")
	s.declare(t, "ops-key", "", domain.ClassBroker, "private_key", "known_hosts")
	s.declare(t, "drive", "", domain.ClassBroker, "token_url", "client_id", "client_secret", "refresh_token")
	page := s.get(t, boss, "/integrations/tools/new")
	for _, want := range []string{`id="t-kind-ssh"`, `<option value="oauth_refresh"`, `<option value="credentials/ops-key/private_key">`, `<option value="credentials/drive/refresh_token">`} {
		if !strings.Contains(page, want) {
			t.Fatalf("the add form lacks %q:\n%s", want, page)
		}
	}
	code, body, loc := s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"hosts"}, "transport": {"ssh"}, "broker_cred": {"credentials/ops-key/private_key"}}, true)
	if code != 303 || loc != "/integrations/tools/hosts?done=added" {
		t.Fatalf("add the SSH server: %d %s %s", code, loc, body)
	}
	if h := server(t, s, "hosts"); !h.Builtin() || h.Auth.Kind != domain.SignInSSHKey || h.Auth.Cred != "credentials/ops-key/private_key" {
		t.Fatalf("the SSH server is stored as %+v", h)
	}
	code, body, _ = s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"drive"}, "transport": {"http"}, "url": {"https://api.example.com/mcp"},
		"sign_in": {"oauth_refresh"}, "broker_cred": {"credentials/drive/refresh_token"}}, true)
	if code != 303 {
		t.Fatalf("add the OAuth server: %d %s", code, body)
	}
	if d := server(t, s, "drive"); d.Auth.Kind != domain.SignInOAuthRefresh || d.Auth.Cred != "credentials/drive/refresh_token" {
		t.Fatalf("the OAuth server is stored as %+v", d)
	}
	// a credential's wrong field is refused in words
	code, body, _ = s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"bad"}, "transport": {"ssh"}, "broker_cred": {"credentials/ops-key/known_hosts"}}, true)
	if code != 422 || !strings.Contains(html.UnescapeString(body), "private_key field") {
		t.Fatalf("the wrong field: %d %s", code, body)
	}
	list := s.get(t, boss, "/integrations/tools")
	if r := row(list, "hosts"); !strings.Contains(r, "SSH") || !strings.Contains(r, "ops-key") || strings.Contains(r, "builtin://") {
		t.Fatalf("the hosts row: %s", r)
	}
	if r := row(list, "drive"); !strings.Contains(r, "OAuth refresh token") {
		t.Fatalf("the drive row: %s", r)
	}
	edit := s.get(t, boss, "/integrations/tools/hosts")
	if !strings.Contains(edit, `id="t-ssh-note"`) || strings.Contains(edit, `id="t-url"`) || strings.Contains(edit, "builtin://") {
		t.Fatalf("the SSH server's page:\n%s", edit)
	}
	if l := s.get(t, guest, "/integrations/tools"); strings.Contains(l, "ops-key") || strings.Contains(l, "credentials/drive") || !strings.Contains(row(l, "hosts"), "SSH key (a credential)") {
		t.Fatalf("a member's list:\n%s", l)
	}
}
