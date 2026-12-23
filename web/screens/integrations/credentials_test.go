package integrations_test

import (
	"agent_orchestrator/web/webtest"
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/skills"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/integrations"
)

// vault is the broker as the page's service sees it: it keeps values (the test may look, the app may not) and answers versions only.
type vault struct {
	mu        sync.Mutex
	vals      map[string][]string
	destroyed []string
}

func (v *vault) Write(_ context.Context, name, value string, _ int64) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.vals[name] = append(v.vals[name], value)
	return nil
}

func (v *vault) Destroy(_ context.Context, name string, _ int64) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.destroyed = append(v.destroyed, name)
	return nil
}

func (v *vault) Meta(context.Context) (map[string]domain.ValueMeta, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := map[string]domain.ValueMeta{}
	for n, vs := range v.vals {
		out[n] = domain.ValueMeta{Version: len(vs)}
	}
	return out, nil
}

type site struct {
	local     *skills.Store // the local skills repository New skill writes
	ts        *httptest.Server
	v         *vault
	creds     *svc.Credentials
	uow       store.UnitOfWork
	conn      func(slug, name string) // the project's connector names the secret ("" takes it out)
	chk       *checker
	lists     func(slug string, servers ...string) // the project's environment lists exactly these tool servers
	seen      func(server string, tools ...string) // the gateway saw these tools of the server
	sk        *skillsStore                         // the skills store of Skill sources
	tok       *tokens                              // the broker's hand-out of a source's token
	skill     func(slug string, skills ...string)  // the project lists these skills
	hb        *hostBroker
	hosts     *svc.CodeHosts
	connector func(t *testing.T, slug, connector, config string) // the project's connector configured by hand (dbtest.Connector)
	oa        *oauthFake
}

func useAsConnector(t *testing.T, s *site, slug, name string) error {
	s.conn(slug, name)
	return nil
}

const pw = "a long enough password"

func newSite(t *testing.T) *site {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hash, _ := core.HashPassword(pw)
	dbtest.User(t, ctx, pool, "boss", "owner", hash)
	dbtest.User(t, ctx, pool, "guest", "member", hash)
	dbtest.NewProject(t, ctx, pool, "demo")
	dbtest.NewProject(t, ctx, pool, "other")
	srv := core.New(pool, 1)
	v := &vault{vals: map[string][]string{}}
	uow := store.UnitOfWork{DB: pool}
	creds := &svc.Credentials{UoW: uow, Vault: v, GlobalMount: "agent_orchestrator"}
	chk := &checker{}
	oa := &oauthFake{}
	tools := &svc.ToolServers{UoW: uow, Checker: chk, OAuth: oa, Never: never{"www.real-site.example"}}
	hb := newHostBroker()
	hosts := &svc.CodeHosts{UoW: uow, Broker: hb, Vault: v, GlobalMount: "agent_orchestrator"}
	sk, tok := newSkillsStore(), &tokens{value: "bot-token"}
	srcs := &svc.SkillSources{UoW: uow, Store: sk, Broker: tok, Credentials: creds}
	script, _ := filepath.Abs("../../../ops/skills/skills.sh")
	dir := t.TempDir()
	local := &skills.Store{Script: script, Repo: filepath.Join(dir, "skills.git"), Export: filepath.Join(dir, "export")}
	integrations.Register(integrations.Deps{Core: srv, Credentials: creds, ToolServers: tools, SkillSources: srcs, LocalSkills: &svc.LocalSkills{UoW: uow, Store: local}, CodeHosts: hosts, Targets: &svc.Targets{UoW: uow, Servers: tools}})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &site{local: local, oa: oa, ts: ts, v: v, creds: creds, uow: uow, chk: chk, sk: sk, tok: tok, hb: hb, hosts: hosts, connector: func(t *testing.T, slug, c, cfg string) { dbtest.Connector(t, ctx, pool, slug, c, cfg) }, skill: func(slug string, skills ...string) { dbtest.ProjectSkills(t, ctx, pool, slug, skills...) }, lists: func(slug string, servers ...string) { dbtest.EnvServers(t, ctx, pool, slug, servers...) },
		seen: func(server string, tools ...string) { dbtest.SeenTools(t, ctx, pool, server, tools...) }, conn: func(slug, name string) { dbtest.ConnectorSecret(t, ctx, pool, slug, "TOKEN", name) }}
}

func (s *site) login(t *testing.T, who string) *http.Client {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := webtest.PostForm(c, s.ts.URL+"/login", url.Values{"login": {who}, "password": {pw}})
	if err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v %v", resp, err)
	}
	return c
}

func (s *site) send(t *testing.T, c *http.Client, method, path string, v url.Values, origin bool) (int, string, string) {
	req, _ := http.NewRequest(method, s.ts.URL+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin {
		req.Header.Set("Origin", s.ts.URL)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header.Get("Location")
}

func (s *site) get(t *testing.T, c *http.Client, path string) string {
	code, body, _ := s.send(t, c, "GET", path, nil, false)
	if code != 200 {
		t.Fatalf("GET %s: %d", path, code)
	}
	return body
}

const hush = "hunter2-never-shown"

// The owner adds a shared tool login (two fields) and a project's secret file, each with its values; the vault gets them, the page shows versions and the class in words, and no
// value reaches the page, a redirect or the history. A rotation is a new version.
func TestTheOwnerAddsSetsAndRotatesWriteOnly(t *testing.T) {
	s := newSite(t)
	c := s.login(t, "boss")
	code, _, loc := s.send(t, c, "POST", "/integrations/credentials", url.Values{"name": {"site-login"}, "scope": {""}, "class": {"tool"},
		"field_1": {"username"}, "value_1": {"admin"}, "field_2": {"password"}, "value_2": {hush}}, true)
	if code != 303 || strings.Contains(loc, hush) || !strings.Contains(loc, "done=added") {
		t.Fatalf("add: %d %s", code, loc)
	}
	if code, _, _ := s.send(t, c, "POST", "/integrations/credentials", url.Values{"name": {"gh"}, "scope": {"demo"}, "class": {"file"}, "field_1": {"value"}, "value_1": {"line1\r\nline2"}}, true); code != 303 {
		t.Fatalf("add a file: %d", code)
	}
	if got := s.v.vals["credentials/site-login/password"]; len(got) != 1 || got[0] != hush {
		t.Fatalf("the vault: %v", s.v.vals)
	}
	if got := s.v.vals["projects/demo/gh/value"]; len(got) != 1 || got[0] != "line1\nline2" {
		t.Fatalf("CRLF must become LF: %q", got)
	}
	page := s.get(t, c, "/integrations/credentials")
	for _, want := range []string{"site-login", "Holds a value: version 1", "Agents never see it.", "The agent and its tools can read it.", "Only demo", "All projects", "Used by nothing."} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(page, hush) {
		t.Fatal("a value is on the page")
	}
	// ui-pass 2026-11-20: a credential's line says its class's sentence once (the template once added it a second time: "Agents never see it. Agents never see it.")
	if strings.Contains(page, "Agents never see it. Agents never see it.") || strings.Contains(page, "can read it. <b>The agent can read it.</b>") {
		t.Error("a credential's class sentence is said twice")
	}
	if code, _, _ := s.send(t, c, "POST", "/integrations/credentials/set", url.Values{"name": {"credentials/site-login/password"}, "value": {"second"}}, true); code != 303 {
		t.Fatalf("rotate: %d", code)
	}
	if page := s.get(t, c, "/integrations/credentials?scope=global"); !strings.Contains(page, "version 2") || strings.Contains(page, "projects/demo/gh") {
		t.Errorf("after a rotation, filtered to shared: %s", page)
	}
	if page := s.get(t, c, "/integrations/credentials?project=demo"); !strings.Contains(page, "projects/demo/gh") || strings.Contains(page, "site-login") {
		t.Errorf("the project tab's filter")
	}
	h, err := s.uow.Read().History().Recent(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range h {
		if strings.Contains(e.Summary+string(e.After)+string(e.Before), hush) {
			t.Fatalf("a value reached the history: %+v", e)
		}
	}
}

// The page's pickers' "New credential…" link comes back to the picker: next is followed when it is a path of this site, and only then.
func TestAddReturnsToThePicker(t *testing.T) {
	s := newSite(t)
	c := s.login(t, "boss")
	_, _, loc := s.send(t, c, "POST", "/integrations/credentials", url.Values{"name": {"npmrc"}, "class": {"file"}, "field_1": {"value"}, "next": {"/projects/demo/environment"}}, true)
	if loc != "/projects/demo/environment" {
		t.Fatalf("next: %q", loc)
	}
	_, _, loc = s.send(t, c, "POST", "/integrations/credentials", url.Values{"name": {"npmrc2"}, "class": {"file"}, "field_1": {"value"}, "next": {"//evil.example/x"}}, true)
	if !strings.HasPrefix(loc, "/integrations/credentials?") {
		t.Fatalf("an outside next was followed: %q", loc)
	}
}

// Remove is refused while anything uses the credential, naming the user with its link; once nothing does, the rows and the vault entry go (Q3).
func TestRemoveRefusedWhileUsedThenDestroysTheVaultEntry(t *testing.T) {
	s := newSite(t)
	c := s.login(t, "boss")
	s.send(t, c, "POST", "/integrations/credentials", url.Values{"name": {"tok"}, "scope": {"demo"}, "class": {"tool"}, "field_1": {"value"}, "value_1": {"x"}}, true)
	// the project's connector names it (the legacy ENV=name line)
	if _, err := s.creds.AllowedByName(context.Background(), "projects/demo/tok/value", domain.For{Use: domain.UseConnector, Project: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := useAsConnector(t, s, "demo", "projects/demo/tok/value"); err != nil {
		t.Fatal(err)
	}
	code, body, _ := s.send(t, c, "POST", "/integrations/credentials/remove", url.Values{"name": {"projects/demo/tok/value"}}, true)
	if code != 409 || !strings.Contains(body, `href="/projects/demo/settings"`) || !strings.Contains(body, "connector demo holds it") {
		t.Fatalf("remove while used: %d %s", code, body)
	}
	if len(s.v.destroyed) != 0 {
		t.Fatal("the vault entry was destroyed while used")
	}
	if err := useAsConnector(t, s, "demo", ""); err != nil {
		t.Fatal(err)
	}
	if code, _, loc := s.send(t, c, "POST", "/integrations/credentials/remove", url.Values{"name": {"projects/demo/tok/value"}}, true); code != 303 || !strings.Contains(loc, "done=removed") {
		t.Fatalf("remove: %d %s", code, loc)
	}
	if len(s.v.destroyed) != 1 || strings.Contains(s.get(t, c, "/integrations/credentials"), "projects/demo/tok") {
		t.Fatalf("after remove: destroyed %v", s.v.destroyed)
	}
}

// Only the owner changes credentials, and only from this site; a member sees the names and classes but no form.
func TestOnlyTheOwnerFromThisSite(t *testing.T) {
	s := newSite(t)
	boss, guest := s.login(t, "boss"), s.login(t, "guest")
	add := url.Values{"name": {"x"}, "class": {"tool"}, "field_1": {"value"}}
	if code, _, _ := s.send(t, guest, "POST", "/integrations/credentials", add, true); code != 403 {
		t.Errorf("a member's add: %d", code)
	}
	if code, _, _ := s.send(t, boss, "POST", "/integrations/credentials", add, false); code != 403 {
		t.Errorf("an add from another site: %d", code)
	}
	if code, _, _ := s.send(t, guest, "POST", "/integrations/credentials/remove", url.Values{"name": {"x"}}, true); code != 403 {
		t.Errorf("a member's remove: %d", code)
	}
	if code, page, _ := s.send(t, guest, "GET", "/integrations/credentials", nil, false); code != 403 || strings.Contains(page, "Who reads a credential") {
		t.Errorf("a member sees the credentials: %d", code)
	}
	if !strings.Contains(s.get(t, boss, "/integrations/credentials"), `data-nav="credentials"`) {
		t.Error("the owner's sidebar lacks Credentials")
	}
	// refusals are in words and keep what was typed (never a value)
	code, body, _ := s.send(t, boss, "POST", "/integrations/credentials", url.Values{"name": {"Bad/Name"}, "class": {"tool"}, "field_1": {"value"}, "value_1": {hush}}, true)
	if code != 422 || !strings.Contains(body, "cannot be used") || strings.Contains(body, hush) || !strings.Contains(body, "Bad/Name") {
		t.Errorf("a bad name: %d", code)
	}
	if code, body, _ := s.send(t, boss, "POST", "/integrations/credentials", url.Values{"name": {"k"}, "class": {"provider_key"}, "field_1": {"value"}}, true); code != 422 || !strings.Contains(body, "provider") {
		t.Errorf("a provider key here: %d", code)
	}
}

// Managed credentials are hidden behind a count, and read only when shown.
func TestManagedAreHiddenBehindACount(t *testing.T) {
	s := newSite(t)
	c := s.login(t, "boss")
	if err := s.uow.Do(context.Background(), func(ctx context.Context, r domain.Repos) error {
		_, err := r.Credentials().Declare(ctx, 1, []domain.Credential{{Name: "memory/ao-p-demo/admin", Class: domain.ClassTool, Vault: domain.VaultRef{Mount: "agent_orchestrator", Path: "memory/ao-p-demo", Field: "admin"}}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	page := s.get(t, c, "/integrations/credentials")
	if strings.Contains(page, "memory/ao-p-demo") || !strings.Contains(page, "Show the 1 credentials Paranoia manages itself") {
		t.Fatal("managed not hidden behind its count")
	}
	page = s.get(t, c, "/integrations/credentials?managed=1")
	if !strings.Contains(page, "memory/ao-p-demo") || strings.Contains(page, `action="/integrations/credentials/set"`) {
		t.Fatal("managed shown read only")
	}
}

// Duplicate as… makes the second credential of the other class with its own name and value.
func TestDuplicateAs(t *testing.T) {
	s := newSite(t)
	c := s.login(t, "boss")
	s.send(t, c, "POST", "/integrations/credentials", url.Values{"name": {"github"}, "scope": {"demo"}, "class": {"tool"}, "field_1": {"token"}, "value_1": {"t"}}, true)
	code, _, loc := s.send(t, c, "POST", "/integrations/credentials/duplicate", url.Values{"from": {"projects/demo/github/token"}, "name": {"github-file"}, "class": {"file"}, "value.token": {"t"}}, true)
	if code != 303 || !strings.Contains(loc, "done=duplicated") {
		t.Fatalf("duplicate: %d %s", code, loc)
	}
	got, err := s.creds.Choices(context.Background(), domain.For{Use: domain.UseEnvFile, Project: "demo"})
	if err != nil || len(got) != 1 || got[0].Name != "projects/demo/github-file/token" || len(s.v.vals["projects/demo/github-file/token"]) != 1 {
		t.Fatalf("the duplicate as a file: %v %+v", err, got)
	}
}

// Review round 1 (ui-pass 2026-11-20): a line is name, class, scope and path, value state and users; a credential with no value keeps Save value in view as its one
// action, and Rotate, Duplicate and Remove sit behind one Change… disclosure; Remove asks first.
func TestCredentialLineKeepsChangesBehindOneDisclosure(t *testing.T) {
	s := newSite(t)
	c := s.login(t, "boss")
	s.send(t, c, "POST", "/integrations/credentials", url.Values{"name": {"empty-one"}, "class": {"tool"}, "field_1": {"value"}}, true)
	s.send(t, c, "POST", "/integrations/credentials", url.Values{"name": {"full-one"}, "class": {"tool"}, "field_1": {"value"}, "value_1": {"v"}}, true)
	page := s.get(t, c, "/integrations/credentials")
	line := func(name string) string {
		i := strings.Index(page, `data-credential="`+name+`"`)
		if i < 0 {
			t.Fatalf("no line for %s", name)
		}
		j := strings.Index(page[i+1:], `data-credential="`)
		if j < 0 {
			return page[i:]
		}
		return page[i : i+1+j]
	}
	empty, full := line("empty-one"), line("full-one")
	if k := strings.Index(empty, "data-change"); k < 0 || !strings.Contains(empty[:k], "Save value") || strings.Contains(empty, "Rotate") {
		t.Errorf("a credential with no value must show Save value before Change…: %s", empty)
	}
	if k := strings.Index(full, "data-change"); k < 0 || strings.Contains(full[:k], "Rotate") || !strings.Contains(full[k:], "Rotate") || !strings.Contains(full[k:], "data-remove-dialog") {
		t.Errorf("Rotate and Remove (opening its dialog) belong behind Change…: %s", full)
	}
	if strings.Contains(page, "removes the credential and destroys its value") {
		t.Error("the long removal sentence is back on the line")
	}
}
