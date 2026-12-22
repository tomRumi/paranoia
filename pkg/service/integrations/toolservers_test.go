package integrations_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/domain/environment"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/service/integrations/memfake"
)

type fakeNever struct{ hosts []string }

func (n fakeNever) NeverHit(_ context.Context, host string) (string, bool, error) {
	for _, h := range n.hosts {
		if h == host {
			return h, true, nil
		}
	}
	return "", false, nil
}

type fakeChecker struct {
	tools   []string
	problem string
	class   string   // what the broker names the problem
	asked   []string // server@project
	err     error    // the broker did not answer
}

func (c *fakeChecker) CheckServer(_ context.Context, server, project string) ([]string, string, string, error) {
	c.asked = append(c.asked, server+"@"+project)
	if c.err != nil {
		return nil, "", "", c.err
	}
	return c.tools, c.class, c.problem, nil
}

func newTools(t *testing.T) (*memfake.Store, *integrations.ToolServers, *integrations.Credentials, *fakeChecker) {
	s, _, creds := newCreds(t)
	s.SetSystem(2)
	ch := &fakeChecker{tools: []string{"open", "click"}}
	return s, &integrations.ToolServers{UoW: s, Checker: ch, Never: fakeNever{hosts: []string{"www.real-site.example"}}, Now: func() time.Time { return time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC) }}, creds, ch
}

func httpServer(name, cred string, scope domain.Scope) domain.ToolServer {
	a := domain.ToolAuth{Kind: domain.SignInNone}
	if cred != "" {
		a = domain.ToolAuth{Kind: domain.SignInToken, Cred: cred}
	}
	return domain.ToolServer{Name: name, Transport: domain.TransportHTTP, URL: "http://127.0.0.1:8321/mcp", Scope: scope, Auth: a}
}

func declared(t *testing.T, c *integrations.Credentials, n domain.NewCredential) domain.Credential {
	t.Helper()
	rows, err := c.Declare(ctx, 1, n, nil)
	if err != nil {
		t.Fatal(err)
	}
	return rows[0]
}

// A server picks tool credentials of its own scope only: global for a global server, the project's own or global for a project's (design M3 §3.5).
func TestToolServerSaveHoldsTheCredentialToItsScope(t *testing.T) {
	s, svc, creds, _ := newTools(t)
	demo, _ := s.PutProject("demo"), s.PutProject("other")
	shared := declared(t, creds, domain.NewCredential{Name: "notes-token", Class: domain.ClassTool, Fields: []string{"value"}})
	mine := declared(t, creds, domain.NewCredential{Name: "site-pw", Scope: domain.Scope{Project: "demo"}, Class: domain.ClassTool, Fields: []string{"value"}})
	file := declared(t, creds, domain.NewCredential{Name: "gh", Scope: domain.Scope{Project: "demo"}, Class: domain.ClassFile, Fields: []string{"value"}})

	if err := svc.Save(ctx, 1, httpServer("notes", shared.Name, domain.Scope{}), true); err != nil {
		t.Fatal(err)
	}
	if h, _ := s.Read().History().Recent(ctx, 1); len(h) != 1 || h[0].Action != "toolserver.added" || h[0].Link != "/integrations/tools/notes" || !strings.Contains(h[0].Summary, "notes-token") {
		t.Fatalf("history: %+v", h)
	}
	if err := svc.Save(ctx, 1, httpServer("site", mine.Name, domain.Scope{}), true); code(err) != 422 || !strings.Contains(err.Error(), "belongs to project") {
		t.Fatalf("a global server with a project's credential: %v", err)
	}
	if err := svc.Save(ctx, 1, httpServer("site", mine.Name, domain.Scope{Project: "other"}), true); code(err) != 422 {
		t.Fatalf("another project's server with demo's credential: %v", err)
	}
	if err := svc.Save(ctx, 1, httpServer("site", mine.Name, domain.Scope{Project: "demo"}), true); err != nil {
		t.Fatal(err)
	}
	if g, _ := svc.Get(ctx, "site"); g.Scope != demo {
		t.Fatalf("scope %+v", g.Scope)
	}
	if err := svc.Save(ctx, 1, httpServer("filed", file.Name, domain.Scope{Project: "demo"}), true); code(err) != 422 || !strings.Contains(err.Error(), "secret file") {
		t.Fatalf("a secret-file credential on a tool server: %v", err)
	}
	if err := svc.Save(ctx, 1, httpServer("ghost", "nope", domain.Scope{}), true); code(err) != 422 {
		t.Fatalf("a credential that is not there: %v", err)
	}
	if err := svc.Save(ctx, 1, httpServer("notes", "", domain.Scope{}), true); code(err) != 422 || !strings.Contains(err.Error(), "exists already") {
		t.Fatalf("an add over an existing name: %v", err)
	}
	if err := svc.Save(ctx, 1, httpServer("nobody", "", domain.Scope{}), false); code(err) != 404 {
		t.Fatalf("an edit of a server that is not there: %v", err)
	}
	real := httpServer("real", "", domain.Scope{})
	real.URL = "https://www.real-site.example/mcp"
	if err := svc.Save(ctx, 1, real, true); code(err) != 422 || !strings.Contains(err.Error(), "never list") {
		t.Fatalf("a never-list address: %v", err)
	}
	blind := &integrations.ToolServers{UoW: s}
	if err := blind.Save(ctx, 1, httpServer("blind", "", domain.Scope{}), true); code(err) != 503 {
		t.Fatalf("no never list: %v", err)
	}
	// the broker's own SSH server has no address to hold to the list, so a never list that cannot be read does not stop it
	if _, err := creds.Declare(ctx, 1, domain.NewCredential{Name: "ops-key", Class: domain.ClassBroker, Fields: []string{"private_key", "known_hosts"}}, nil); err != nil {
		t.Fatal(err)
	}
	sshs := domain.ToolServer{Name: "hosts", Transport: domain.TransportHTTP, URL: domain.BuiltinSSH, Auth: domain.ToolAuth{Kind: domain.SignInSSHKey, Cred: "credentials/ops-key/private_key"}}
	if err := blind.Save(ctx, 1, sshs, true); err != nil {
		t.Fatalf("the SSH server with no never list: %v", err)
	}
	tpl := httpServer("tpl", "", domain.Scope{})
	tpl.Auth = domain.ToolAuth{Kind: domain.SignInTemplate, Path: "m/ao-p-{project}", Field: "run.{agent}"}
	if err := svc.Save(ctx, 1, tpl, true); code(err) != 422 || !strings.Contains(err.Error(), "template") {
		t.Fatalf("a template from the page: %v", err)
	}
}

// What a server holds already is kept (deputy_tools' managed token); its scope cannot narrow to one project while another project uses it.
func TestToolServerEditKeepsWhatItHoldsAndRefusesANarrowScopeInUse(t *testing.T) {
	s, svc, _, _ := newTools(t)
	demo, other := s.PutProject("demo"), s.PutProject("other")
	if err := s.Do(ctx, func(ctx context.Context, r domain.Repos) error {
		_, err := r.Credentials().Declare(ctx, 1, []domain.Credential{{Name: "deputy-tools-token", Class: domain.ClassTool, Vault: domain.VaultRef{Mount: "agent_orchestrator", Path: "services/deputy-tools", Field: "token"}}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	dep := s.PutServer(domain.ToolServer{Name: "deputy_tools", Transport: domain.TransportHTTP, URL: "http://127.0.0.1:8330/mcp", OwnerAgent: "deputy", Auth: domain.ToolAuth{Kind: domain.SignInToken, Cred: "deputy-tools-token"}})
	edit := dep
	edit.Note = "the deputy's own"
	if err := svc.Save(ctx, 1, edit, false); err != nil {
		t.Fatalf("an edit keeping the managed token it holds: %v", err)
	}
	if g, _ := svc.Get(ctx, "deputy_tools"); g.OwnerAgent != "deputy" || g.Note != "the deputy's own" || g.Seeded {
		t.Fatalf("after the edit: %+v", g)
	}
	fresh := httpServer("fresh", "deputy-tools-token", domain.Scope{})
	if err := svc.Save(ctx, 1, fresh, true); code(err) != 422 || !strings.Contains(err.Error(), "Paranoia itself") {
		t.Fatalf("a managed token picked anew: %v", err)
	}
	if err := svc.Save(ctx, 1, httpServer("shared", "", domain.Scope{}), true); err != nil {
		t.Fatal(err)
	}
	sh, _ := svc.Get(ctx, "shared")
	s.PutServerUse(sh.ID, domain.Use{Kind: domain.UseSlot, Name: "target", Project: other.Project, Href: "/projects/other/settings"})
	if err := svc.Save(ctx, 1, httpServer("shared", "", demo), false); code(err) != 422 || !strings.Contains(err.Error(), "the slot target of project other") {
		t.Fatalf("narrowing a server another project uses: %v", err)
	}
}

// A2.6: a project's target is a use like its environment and its slot: a global server that project "other" has as a target cannot be narrowed to "demo", and a credential of "demo" cannot be put on it
// (demo's credential would reach other's runs).
func TestToolServerUsedAsATargetCannotBeNarrowedOrGivenAnotherProjectsCredential(t *testing.T) {
	s, svc, creds, _ := newTools(t)
	demo, other := s.PutProject("demo"), s.PutProject("other")
	if err := svc.Save(ctx, 1, httpServer("shared", "", domain.Scope{}), true); err != nil {
		t.Fatal(err)
	}
	sh, _ := svc.Get(ctx, "shared")
	s.PutServerUse(sh.ID, domain.Use{Kind: domain.UseTarget, Name: "site", Project: other.Project, Href: "/projects/other/targets"})
	if err := svc.Save(ctx, 1, httpServer("shared", "", demo), false); code(err) != 422 || !strings.Contains(err.Error(), "the target site of project other") {
		t.Fatalf("narrowing a server another project has as a target: %v", err)
	}
	c := declared(t, creds, domain.NewCredential{Name: "demo-token", Scope: demo, Class: domain.ClassTool, Fields: []string{"value"}})
	if err := svc.Save(ctx, 1, httpServer("shared", c.Name, demo), false); code(err) != 422 || !strings.Contains(err.Error(), "uses this server") {
		t.Fatalf("a credential of demo on a server narrowed to demo that other has as a target: %v", err)
	}
}

func TestToolServerCheck(t *testing.T) {
	s, svc, _, ch := newTools(t)
	s.PutProject("demo")
	if err := svc.Save(ctx, 1, httpServer("site", "", domain.Scope{Project: "demo"}), true); err != nil {
		t.Fatal(err)
	}
	c, err := svc.Check(ctx, "site")
	if err != nil || !c.Check.OK || !strings.Contains(c.Check.Text, "offers 2 tools (open, click)") || ch.asked[0] != "site@demo" {
		t.Fatalf("check: %+v %v %v", c, err, ch.asked)
	}
	if g, _ := svc.Get(ctx, "site"); !g.LastCheck.OK || g.LastCheck.At.IsZero() || g.LastCheck.Text != c.Check.Text {
		t.Fatalf("the check is kept: %+v", g.LastCheck)
	}
	ch.problem = "site does not answer (connection refused)."
	if c, _ := svc.Check(ctx, "site"); c.Check.OK || c.Check.Class != domain.ClassUnreachable || !strings.Contains(c.Check.Detail, "connection refused") {
		t.Fatalf("a failed check is classed and keeps its raw text: %+v", c)
	}
	if err := svc.Save(ctx, 1, domain.ToolServer{Name: "playwright", Transport: domain.TransportStdio, Command: []string{"pw-mcp"}}, true); err != nil {
		t.Fatal(err)
	}
	s.PutEnv("template", "", nil)
	s.PutEnv("demo", "demo", []string{"playwright"})
	c, err = svc.Check(ctx, "playwright")
	if err != nil || !c.Check.OK || !strings.Contains(c.Check.Text, "Carried by the images of: demo") || !strings.Contains(c.Check.Text, "Not by: template") {
		t.Fatalf("a stdio check: %+v %v", c, err)
	}
	none := &integrations.ToolServers{UoW: s}
	if _, err := none.Check(ctx, "site"); code(err) != 503 {
		t.Fatalf("no broker: %v", err)
	}
}

// envWith makes the environment of a project with the tool servers every run of it also gets, and the answers of its slots.
func envWith(t *testing.T, s *memfake.Store, project string, extra []int64) {
	t.Helper()
	s.PutEnv(project, project, nil)
	err := s.Do(ctx, func(ctx context.Context, r domain.Repos) error {
		c, err := r.Environments().Get(ctx, project)
		if err != nil {
			return err
		}
		_, err = r.Environments().Save(ctx, 1, project, c.Version, environment.Change{Limits: c.Limits, Extra: extra, Slots: map[string]environment.SlotAnswer{}, Egress: c.Egress, Files: c.Files})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Remove releases what holds a server: an environment that lists it gets a next version without it; a slot that names it needs another server picked; a run that is going refuses
// it; a server the seed wrote goes too (its row stays a tombstone, so the seed does not write it again).
func TestToolServerRemove(t *testing.T) {
	s, svc, _, _ := newTools(t)
	s.PutProject("demo")
	if err := svc.Save(ctx, 1, httpServer("site", "", domain.Scope{}), true); err != nil {
		t.Fatal(err)
	}
	if err := svc.Save(ctx, 1, httpServer("other", "", domain.Scope{}), true); err != nil {
		t.Fatal(err)
	}
	s.PutProject("elsewhere")
	if err := svc.Save(ctx, 1, httpServer("elsewhere_site", "", domain.Scope{Project: "elsewhere"}), true); err != nil {
		t.Fatal(err)
	}
	s.PutServer(domain.ToolServer{Name: "memory", Transport: domain.TransportHTTP, URL: "http://127.0.0.1:1/mcp", AllRuns: true}) // given to every run: no slot's answer
	site, _ := svc.Get(ctx, "site")
	other, _ := svc.Get(ctx, "other")
	envWith(t, s, "demo", []int64{site.ID, other.ID})
	s.PutServerUse(site.ID, domain.Use{Kind: domain.UseEnvironment, Name: "demo", Project: "demo", Href: "/projects/demo/environment"})
	s.PutServerUse(site.ID, domain.Use{Kind: domain.UseSlot, Name: "web", Project: "demo", Href: "/projects/demo/environment#env-slots"})
	s.PutServerUse(site.ID, domain.Use{Kind: domain.UseLiveRun, Name: "demo-12", Project: "demo", Href: "/runs/12"})
	p, err := svc.Removal(ctx, "site")
	if err != nil || len(p.Holders) != 2 || len(p.Live) != 1 || p.Live[0].Href != "/runs/12" || !p.Holders[0].Releasable || p.Holders[1].Needs != domain.ObjToolServer || !slices.Equal(p.Choices[domain.ObjToolServer], []string{"other"}) {
		t.Fatalf("the plan: %+v %v", p, err)
	}
	err = svc.Remove(ctx, 1, "site")
	var cr *domain.CannotRemove
	if !errors.As(err, &cr) || integrations.Code(err) != 409 || !strings.Contains(err.Error(), "run demo-12") {
		t.Fatalf("a server a run is using: %v", err)
	}
	if c, _ := s.Read().Environments().Get(ctx, "demo"); c.Version != 2 {
		t.Fatalf("a refused Remove wrote a version: %+v", c)
	}
	s.ClearServerUses(site.ID, domain.UseLiveRun)
	err = svc.Remove(ctx, 1, "site")
	if !errors.As(err, &cr) || len(cr.Open) != 1 || cr.Open[0].Name != "web" || !strings.Contains(err.Error(), "needs another tool server") {
		t.Fatalf("a slot that names it, no replacement: %v", err)
	}
	for _, bad := range []string{"memory", "elsewhere_site"} { // the Environment form's rule for a slot: not a server given by a rule of its own, not another project's
		if err := svc.RemoveWith(ctx, 1, "site", domain.Replacements{domain.ObjToolServer: bad}); code(err) != 422 {
			t.Fatalf("%s as a slot's replacement: %v", bad, err)
		}
	}
	if err := svc.RemoveWith(ctx, 1, "site", domain.Replacements{domain.ObjToolServer: "site"}); code(err) != 422 {
		t.Fatalf("the server itself as its replacement: %v", err)
	}
	if err := svc.RemoveWith(ctx, 1, "site", domain.Replacements{domain.ObjToolServer: "other"}); err != nil {
		t.Fatal(err)
	}
	c, _ := s.Read().Environments().Get(ctx, "demo")
	if c.Version != 4 || !slices.Equal(c.Extra, []int64{other.ID}) || c.Slots["web"].Server != other.ID {
		t.Fatalf("the environment after the release: %+v", c)
	}
	if _, err := svc.Get(ctx, "site"); code(err) != 404 {
		t.Fatalf("still there: %v", err)
	}
	h, _ := s.Read().History().Recent(ctx, 4)
	if h[0].Action != "toolserver.removed" || !strings.Contains(h[0].Summary, "released 2 holder(s)") || h[1].Action != "env.saved" || h[2].Action != "env.saved" {
		t.Fatalf("history: %+v", h)
	}
	memo := s.PutServer(domain.ToolServer{Name: "project_memory", Transport: domain.TransportHTTP, URL: "http://127.0.0.1:8765/mcp", AllRuns: true})
	if err := svc.Remove(ctx, 1, memo.Name); err != nil {
		t.Fatalf("a seeded server: %v", err)
	}
}

// An environment's save takes ticks the picker offers, and keeps what it lists already.
func TestPickableHoldsTheTicksToThePicker(t *testing.T) {
	s, svc, _, _ := newTools(t)
	s.PutProject("demo")
	s.PutProject("other")
	ids := map[string]int64{}
	for _, x := range []domain.ToolServer{httpServer("shared", "", domain.Scope{}), httpServer("demo_site", "", domain.Scope{Project: "demo"}), httpServer("other_site", "", domain.Scope{Project: "other"})} {
		if err := svc.Save(ctx, 1, x, true); err != nil {
			t.Fatal(err)
		}
		g, _ := svc.Get(ctx, x.Name)
		ids[x.Name] = g.ID
	}
	ids["memory"] = s.PutServer(domain.ToolServer{Name: "memory", Transport: domain.TransportHTTP, URL: "http://127.0.0.1:1/mcp", AllRuns: true}).ID
	ids["deputy"] = s.PutServer(domain.ToolServer{Name: "deputy_tools", Transport: domain.TransportHTTP, URL: "http://127.0.0.1:2/mcp", OwnerAgent: "deputy"}).ID
	if err := svc.Pickable(ctx, "demo", []int64{ids["shared"], ids["demo_site"]}, nil); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"other_site": "project other's own", "memory": "every run", "deputy": "deputy's own"} {
		if err := svc.Pickable(ctx, "demo", []int64{ids[name]}, nil); code(err) != 422 || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := svc.Pickable(ctx, "demo", []int64{ids["other_site"]}, []int64{ids["other_site"]}); err != nil {
		t.Errorf("what the environment lists already is kept: %v", err)
	}
	if err := svc.Pickable(ctx, "", []int64{ids["demo_site"]}, nil); code(err) != 422 {
		t.Errorf("the template is offered no project's own: %v", err)
	}
	if err := svc.Pickable(ctx, "demo", []int64{424242}, nil); code(err) != 422 {
		t.Errorf("an id that is no server: %v", err)
	}
}

// A broker that does not answer is THIS press's outcome: it is recorded with its time, so a server that was green is not shown green as the answer to the press.
func TestToolServerCheckWithTheBrokerDownIsTheCurrentResult(t *testing.T) {
	s, svc, _, ch := newTools(t)
	s.PutProject("demo")
	if err := svc.Save(ctx, 1, httpServer("site", "", domain.Scope{Project: "demo"}), true); err != nil {
		t.Fatal(err)
	}
	first, err := svc.Check(ctx, "site")
	if err != nil || !first.Check.OK {
		t.Fatalf("green first: %+v %v", first, err)
	}
	later := time.Date(2026, 11, 18, 9, 30, 0, 0, time.UTC)
	svc.Now = func() time.Time { return later }
	ch.err = errors.New("the broker did not answer")
	c, err := svc.Check(ctx, "site")
	if err != nil || c.Check.OK || c.Check.Class != domain.ClassInternal || !c.Check.At.Equal(later) {
		t.Fatalf("the failed press: %+v %v", c.Check, err)
	}
	g, _ := svc.Get(ctx, "site")
	o := g.LastCheck.Owner(domain.KindToolServer, "site")
	if g.LastCheck.OK || !g.LastCheck.At.Equal(later) || !strings.Contains(o.Text, "did not answer") || strings.Contains(o.Text, "broker") || !strings.Contains(o.Detail, "the broker did not answer") {
		t.Fatalf("the page must show the failure, not the old green: %+v %+v", g.LastCheck, o)
	}
}
