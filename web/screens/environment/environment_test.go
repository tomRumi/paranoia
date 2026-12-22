package environment

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
	envsvc "agent_orchestrator/pkg/service/environment"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/service/integrations/memfake"
	"agent_orchestrator/web/core"
)

// site is the screen on the in-memory store: no database, no shell (the page body is the answer), a user per request by the X-Role header.
type site struct {
	ts  *httptest.Server
	st  *memfake.Store
	env *envsvc.Service
}

func newSite(t *testing.T) *site {
	st := memfake.New(1)
	st.PutSetting("egress_never_hosts", `["www.real-site.example"]`)
	demo := st.PutProject("demo")
	st.PutEnv("template", "", nil)
	st.PutWorkflow("demo", []environment.WorkflowNode{{ID: "n3", Name: "Write scope", Agent: "architect", Mode: "ro", Slots: []string{"target", "project_memory"}},
		{ID: "n8", Name: "Build", Agent: "engineer", Mode: "rw", Slots: []string{"target", "playwright"}}, {ID: "n4", Name: "Owner OK"}})
	st.PutAgentRole(environment.AgentRole{Name: "architect", Harness: "fake", HarnessVersion: "1", Proven: true, Provider: "fake-provider", Model: "m"})
	st.PutServer(integrations.ToolServer{Name: "site", Transport: integrations.TransportHTTP, URL: "http://site.test/mcp"})
	if err := st.Do(context.Background(), func(ctx context.Context, r integrations.Repos) error {
		_, err := r.Credentials().Declare(ctx, 1, integrations.NewCredential{Name: "admin-password", Scope: demo, Class: integrations.ClassFile, Fields: []string{"value"}, GlobalMount: "agent_orchestrator"}.Rows())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	creds := &svc.Credentials{UoW: st}
	env := &envsvc.Service{UoW: st, Credentials: creds, ToolServers: &svc.ToolServers{UoW: st},
		Pin: func(_ context.Context, ref string) (environment.Pin, error) {
			return environment.Pin{Ref: ref, Digest: "sha256:pinned"}, nil
		}}
	s := newS(Deps{Env: env}, func(w http.ResponseWriter, _ *http.Request, _ *core.User, status int, p core.Page) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(status)
		io.WriteString(w, string(p.Body))
	})
	mux := http.NewServeMux()
	s.routes(mux, func(_ bool, h handler) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			h(w, r, &core.User{ID: 1, Login: "boss", Role: r.Header.Get("X-Role")})
		}
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return &site{ts: ts, st: st, env: env}
}

func (s *site) do(t *testing.T, role, method, path string, v url.Values) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(method, s.ts.URL+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Role", role)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header.Get("Location")
}

// form is the form as it opens on the current version.
func (s *site) form(t *testing.T) url.Values {
	c, err := s.env.Find(context.Background(), envsvc.Ref{Project: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	return url.Values{"base_version": {strconv.Itoa(c.Version)}, "memory": {c.Limits.Memory}, "cpus": {"2"}, "pids": {strconv.Itoa(c.Limits.Pids)}, "state_max_mb": {strconv.Itoa(c.Limits.StateMB)}}
}

// bootstrap says whether a page keeps off the grid classes that collide with app.css's own .row and .col (PR #108 went red on the 390 px suite for it).
func noGrid(t *testing.T, page string) {
	t.Helper()
	for _, m := range regexp.MustCompile(`class="([^"]*)"`).FindAllStringSubmatch(page, -1) {
		for _, c := range strings.Fields(m[1]) {
			if c == "row" || c == "col" || strings.HasPrefix(c, "col-") {
				t.Errorf("the page uses the grid class %q: %s", c, m[0])
			}
		}
	}
}

// The Container tab shows the image, the limits, the tool servers (one select per slot the workflow asks for, except the target slot, which the Targets tab answers), the skills and the
// harness, each naming where its choices come from; the other two parts are on their own tabs.
func TestTheContainerTabShowsItsPartsAndNotTheOthers(t *testing.T) {
	s := newSite(t)
	code, page, _ := s.do(t, "owner", "GET", "/projects/demo/container", nil)
	if code != 200 {
		t.Fatalf("GET: %d %s", code, page)
	}
	for _, want := range []string{`id="env-image"`, `id="env-tools"`, `id="env-slots"`, `id="env-skills"`, `id="env-harness"`, `id="env-limits"`, `id="env-summary"`,
		`href="/integrations/tools"`, `href="/integrations/skills"`, `href="/projects/demo/environment/image"`, `href="/agents/architect/config"`,
		`data-slot="target"`, `data-slot-targets`, `id="env-targets-link"`, `href="/projects/demo/targets"`, `data-slot="playwright"`, `name="slot_playwright"`, `None: this project has none`, `action="/projects/demo/container"`, `id="save"`, `class="card`} {
		if !strings.Contains(page, want) {
			t.Errorf("the tab lacks %s", want)
		}
	}
	for _, not := range []string{`name="slot_target"`, `id="env-network"`, `id="env-secrets"`, `data-secret=`, `name="egress"`, `data-slot="project_memory"`} {
		if strings.Contains(page, not) {
			t.Errorf("the tab shows %s", not)
		}
	}
	noGrid(t, page)
}

func TestTheWebsitesAndSecretsTabsShowTheirOwnPart(t *testing.T) {
	s := newSite(t)
	_, page, _ := s.do(t, "owner", "GET", "/projects/demo/websites", nil)
	for _, want := range []string{`id="env-network"`, `name="egress"`, `id="env-never"`, `action="/projects/demo/websites"`, `id="save"`} {
		if !strings.Contains(page, want) {
			t.Errorf("websites lacks %s", want)
		}
	}
	for _, not := range []string{`id="env-limits"`, `id="env-secrets"`, `id="env-skills"`} {
		if strings.Contains(page, not) {
			t.Errorf("websites shows %s", not)
		}
	}
	noGrid(t, page)
	_, page, _ = s.do(t, "owner", "GET", "/projects/demo/secrets", nil)
	for _, want := range []string{`id="env-secrets"`, `data-secret="admin-password"`, `href="/integrations/credentials"`, `action="/projects/demo/secrets"`, `id="save"`, `id="env-versions"`} {
		if !strings.Contains(page, want) {
			t.Errorf("secrets lacks %s", want)
		}
	}
	for _, not := range []string{`id="env-limits"`, `id="env-network"`, `id="env-tools"`} {
		if strings.Contains(page, not) {
			t.Errorf("secrets shows %s", not)
		}
	}
	noGrid(t, page)
}

// Each tab saves its own part as one new version, keeps the others, returns to itself; a stale form is refused in words with what was typed kept; a member reads and saves nothing.
func TestEachTabSavesItsPartRefusesAStaleFormAndIsReadOnlyForAMember(t *testing.T) {
	s := newSite(t)
	f := s.form(t)
	f.Set("slot_playwright", envsvc.NoneChoice)
	f.Set("memory", "3g")
	f.Set("egress", "ignored.example.org rw") // not this tab's field
	code, _, loc := s.do(t, "owner", "POST", "/projects/demo/container", f)
	if code != 303 || !strings.HasPrefix(loc, "/projects/demo/container?saved=") {
		t.Fatalf("save container: %d %s", code, loc)
	}
	c, _ := s.env.Find(context.Background(), envsvc.Ref{Project: "demo"})
	if c.Slots["target"].Server != 0 || !c.Slots["playwright"].None || c.Limits.Memory != "3g" || len(c.Egress) != 0 {
		t.Fatalf("saved %+v", c)
	}
	w := s.form(t)
	w.Set("egress", "files.example.org rw")
	w.Set("memory", "9g") // not this tab's field
	code, _, loc = s.do(t, "owner", "POST", "/projects/demo/websites", w)
	if code != 303 || !strings.HasPrefix(loc, "/projects/demo/websites?saved=") {
		t.Fatalf("save websites: %d %s", code, loc)
	}
	if c, _ = s.env.Find(context.Background(), envsvc.Ref{Project: "demo"}); len(c.Egress) != 1 || c.Limits.Memory != "3g" || !c.Slots["playwright"].None {
		t.Fatalf("saved %+v", c)
	}
	k := s.form(t)
	form, _ := s.env.Form(context.Background(), envsvc.Ref{Project: "demo"})
	id := strconv.FormatInt(form.Files[0].ID, 10)
	k.Set("sec_use_"+id, "on")
	k.Set("sec_file_"+id, "admin-password")
	if code, _, loc = s.do(t, "owner", "POST", "/projects/demo/secrets", k); code != 303 || !strings.HasPrefix(loc, "/projects/demo/secrets?saved=") {
		t.Fatalf("save secrets: %d %s", code, loc)
	}
	if c, _ = s.env.Find(context.Background(), envsvc.Ref{Project: "demo"}); len(c.Files) != 1 || len(c.Egress) != 1 {
		t.Fatalf("saved %+v", c)
	}
	f.Set("memory", "4g") // f is on an older version now
	code, page, _ := s.do(t, "owner", "POST", "/projects/demo/container", f)
	if code != 409 || !strings.Contains(page, "saved meanwhile") || !strings.Contains(page, `value="4g"`) {
		t.Fatalf("a stale save: %d", code)
	}
	w = s.form(t)
	w.Set("egress", "real.example.org rw")
	s.st.PutSetting("egress_never_hosts", `["real.example.org"]`)
	if code, page, _ = s.do(t, "owner", "POST", "/projects/demo/websites", w); code != 422 || !strings.Contains(page, "no list, ever") || !strings.Contains(page, "real.example.org rw") {
		t.Fatalf("a never-list host: %d %s", code, page)
	}
	for _, tab := range []string{"container", "websites", "secrets"} {
		if code, _, _ := s.do(t, "member", "POST", "/projects/demo/"+tab, s.form(t)); code != 403 {
			t.Fatalf("a member's save on %s: %d", tab, code)
		}
		_, page, _ = s.do(t, "member", "GET", "/projects/demo/"+tab, nil)
		if strings.Contains(page, `id="save"`) {
			t.Fatalf("a member is offered a save on %s", tab)
		}
	}
}

// The old addresses answer 308 to the page that holds the part now: a project's environment, the slot box's post, the environments list and an environment by its name.
func TestTheOldAddressesRedirect(t *testing.T) {
	s := newSite(t)
	for _, c := range []struct{ method, path, to string }{{"POST", "/projects/demo/mcp/slot", "/projects/demo/container"}, {"GET", "/projects/demo/environment", "/projects/demo/container"},
		{"GET", "/environments", "/integrations/defaults"}, {"GET", "/environments/template", "/integrations/defaults"}, {"POST", "/environments/template", "/integrations/defaults"},
		{"GET", "/environments/demo", "/projects/demo/container"}, {"POST", "/environments/demo", "/projects/demo/container"}, {"GET", "/integrations/defaults/template", "/integrations/defaults"}} {
		if code, _, loc := s.do(t, "owner", c.method, c.path, url.Values{}); code != 308 || loc != c.to {
			t.Fatalf("%s %s: %d %s", c.method, c.path, code, loc)
		}
	}
	if code, _, _ := s.do(t, "owner", "GET", "/projects/nope/container", nil); code != 404 {
		t.Fatalf("a missing project: %d", code)
	}
	if code, _, _ := s.do(t, "owner", "GET", "/environments/nothing", nil); code != 404 {
		t.Fatalf("an environment that is no page: %d", code)
	}
}

// Defaults for new projects is the template's environment in one form: the image to pin, every part, no slots; a save changes every part it holds.
func TestTheDefaultsPageHoldsEveryPartInOneForm(t *testing.T) {
	s := newSite(t)
	code, page, _ := s.do(t, "owner", "GET", "/integrations/defaults", nil)
	if code != 200 || !strings.Contains(page, `id="image_ref"`) || strings.Contains(page, `id="env-slots"`) || !strings.Contains(page, "Defaults for new projects") {
		t.Fatalf("the defaults page: %d", code)
	}
	for _, want := range []string{`id="env-network"`, `id="env-secrets"`, `id="env-limits"`, `id="env-skills"`, `action="/integrations/defaults"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the defaults page lacks %s", want)
		}
	}
	noGrid(t, page)
	c, _ := s.env.Find(context.Background(), envsvc.Ref{Name: "template"})
	f := url.Values{"base_version": {strconv.Itoa(c.Version)}, "image_ref": {"localhost/next"}, "memory": {"2g"}, "cpus": {"2"}, "pids": {"256"}, "state_max_mb": {"512"}, "egress": {"files.example.org rw"}}
	if code, _, loc := s.do(t, "owner", "POST", "/integrations/defaults", f); code != 303 || !strings.HasPrefix(loc, "/integrations/defaults?saved=") {
		t.Fatalf("save: %d %s", code, loc)
	}
	if c, _ = s.env.Find(context.Background(), envsvc.Ref{Name: "template"}); c.Image.Ref != "localhost/next" || len(c.Egress) != 1 || c.Limits.Memory != "2g" {
		t.Fatalf("saved %+v", c)
	}
	if code, _, _ := s.do(t, "member", "POST", "/integrations/defaults", f); code != 403 {
		t.Fatalf("a member's save: %d", code)
	}
}

// The Image page's "use an image on this box" pins it as a new version and returns there.
func TestAnImageOnThisBoxIsPinned(t *testing.T) {
	s := newSite(t)
	code, _, loc := s.do(t, "owner", "POST", "/projects/demo/environment/image/pin", url.Values{"image_ref": {"localhost/tools"}})
	if code != 303 || !strings.HasPrefix(loc, "/projects/demo/environment/image?pinned=") {
		t.Fatalf("pin: %d %s", code, loc)
	}
	if c, _ := s.env.Find(context.Background(), envsvc.Ref{Project: "demo"}); c.Image.Ref != "localhost/tools" || c.Image.Digest != "sha256:pinned" {
		t.Fatalf("pinned %+v", c.Image)
	}
}
