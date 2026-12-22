package memfake

import (
	"context"
	"slices"
	"testing"
	"time"

	"agent_orchestrator/pkg/domain/integrations"
)

// The tool server cases of RunContract (design M3 §7.2).

func saveServer(t *testing.T, b Backend, w integrations.ToolServerSave) (int64, bool, error) {
	t.Helper()
	var id int64
	var wrote bool
	err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) (err error) {
		id, wrote, err = r.ToolServers().Save(ctx, w)
		return err
	})
	return id, wrote, err
}

func mustSave(t *testing.T, b Backend, w integrations.ToolServerSave) int64 {
	t.Helper()
	id, wrote, err := saveServer(t, b, w)
	if err != nil || !wrote || id == 0 {
		t.Fatalf("save %s: id %d wrote %v: %v", w.Server.Name, id, wrote, err)
	}
	return id
}

func getServer(t *testing.T, b Backend, name string) integrations.ToolServer {
	t.Helper()
	s, err := b.UoW.Read().ToolServers().Get(bg, name)
	if err != nil {
		t.Fatalf("Get %s: %v", name, err)
	}
	return s
}

func person(b Backend, s integrations.ToolServer) integrations.ToolServerSave {
	return integrations.ToolServerSave{Server: s, By: b.Actor, Person: true}
}

func serverNames(ss []integrations.ToolServer) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Name)
	}
	return out
}

func toolServersSaveGetList(t *testing.T, b Backend) {
	tok := declare(t, b, integrations.NewCredential{Name: "notes-token", Class: integrations.ClassTool, Fields: []string{"value"}})[0]
	login := declare(t, b, integrations.NewCredential{Name: "site-login", Class: integrations.ClassTool, Fields: []string{"username", "password"}})
	notes := integrations.ToolServer{Name: "notes", Transport: integrations.TransportHTTP, URL: "http://127.0.0.1:8321/mcp", Tools: []string{"recall", "learn"},
		Auth: integrations.ToolAuth{Kind: integrations.SignInToken, Cred: tok.Name}, Keeps: true, Note: "the notes"}
	id := mustSave(t, b, person(b, notes))
	got := getServer(t, b, "notes")
	if got.ID != id || got.Transport != "http" || got.URL != notes.URL || !slices.Equal(got.Tools, notes.Tools) || got.Auth.Kind != integrations.SignInToken || got.Auth.Cred != tok.Name ||
		!got.Keeps || got.Note != "the notes" || !got.Scope.Global() || got.Seeded || got.AllRuns {
		t.Fatalf("read back: %+v", got)
	}
	site := integrations.ToolServer{Name: "site", Transport: integrations.TransportHTTP, URL: "https://site.example/mcp",
		Auth: integrations.ToolAuth{Kind: integrations.SignInBasic, Cred: login[1].Name, User: login[0].Name}}
	mustSave(t, b, person(b, site))
	if g := getServer(t, b, "site"); g.Auth.Kind != integrations.SignInBasic || g.Auth.Cred != login[1].Name || g.Auth.User != login[0].Name {
		t.Fatalf("basic read back: %+v", g.Auth)
	}
	drive := declare(t, b, integrations.NewCredential{Name: "drive", Class: integrations.ClassBroker, Fields: []string{"token_url", "client_id", "client_secret", "refresh_token"}})
	opsKey := declare(t, b, integrations.NewCredential{Name: "ops-key", Class: integrations.ClassBroker, Fields: []string{"private_key", "known_hosts"}})
	mustSave(t, b, person(b, integrations.ToolServer{Name: "drive", Transport: integrations.TransportHTTP, URL: "https://api.example/mcp",
		Auth: integrations.ToolAuth{Kind: integrations.SignInOAuthRefresh, Cred: drive[3].Name}}))
	mustSave(t, b, person(b, integrations.ToolServer{Name: "hosts", Transport: integrations.TransportHTTP, URL: integrations.BuiltinSSH,
		Auth: integrations.ToolAuth{Kind: integrations.SignInSSHKey, Cred: opsKey[0].Name}}))
	if g := getServer(t, b, "drive"); g.Auth.Kind != integrations.SignInOAuthRefresh || g.Auth.Cred != drive[3].Name || g.Builtin() {
		t.Fatalf("oauth refresh read back: %+v", g)
	}
	if g := getServer(t, b, "hosts"); g.Auth.Kind != integrations.SignInSSHKey || g.Auth.Cred != opsKey[0].Name || !g.Builtin() {
		t.Fatalf("ssh read back: %+v", g)
	}
	browser := integrations.ToolServer{Name: "browser", Transport: integrations.TransportStdio, Command: []string{"npx", "@playwright/mcp", "--headless"}, Note: "a browser"}
	mustSave(t, b, person(b, browser))
	if g := getServer(t, b, "browser"); g.Transport != "stdio" || !slices.Equal(g.Command, browser.Command) || g.URL != "" || g.Auth.Kind != integrations.SignInNone || g.Note != "a browser" {
		t.Fatalf("stdio read back: %+v", g)
	}
	browser.Command = []string{"npx", "@playwright/mcp"}
	mustSave(t, b, person(b, browser))
	if g := getServer(t, b, "browser"); !slices.Equal(g.Command, browser.Command) {
		t.Fatalf("a stdio server's command is edited: %v", g.Command)
	}
	all, err := b.UoW.Read().ToolServers().List(bg)
	if err != nil || !slices.Equal(serverNames(all), []string{"browser", "drive", "hosts", "notes", "site"}) {
		t.Fatalf("List: %v %v", serverNames(all), err)
	}
	// a credential that is not there, a kind that would change, an edit outside a unit
	ghost := notes
	ghost.Name, ghost.Auth.Cred = "ghost", "no-such-credential"
	if _, _, err := saveServer(t, b, person(b, ghost)); refusalCode(err) != 422 {
		t.Errorf("a missing credential: want 422, got %v", err)
	}
	flip := notes
	flip.Name, flip.Transport, flip.URL, flip.Command, flip.Auth = "browser", integrations.TransportHTTP, "http://127.0.0.1:1/mcp", nil, integrations.ToolAuth{Kind: integrations.SignInNone}
	if _, _, err := saveServer(t, b, person(b, flip)); refusalCode(err) != 409 {
		t.Errorf("a stdio server made HTTP: want 409, got %v", err)
	}
	if g := getServer(t, b, "browser"); g.Transport != "stdio" || g.URL != "" {
		t.Errorf("the refused kind change left %+v", g)
	}
	if _, _, err := b.UoW.Read().ToolServers().Save(bg, person(b, notes)); err == nil {
		t.Error("a save through Read was accepted")
	}
	if _, err := b.UoW.Read().ToolServers().Get(bg, "ghost"); refusalCode(err) != 404 {
		t.Errorf("Get of a missing server: want 404, got %v", err)
	}
}

func toolServersSeedLeavesAPersonsRow(t *testing.T, b Backend) {
	memo := integrations.ToolServer{Name: "memo", Transport: integrations.TransportHTTP, URL: "http://127.0.0.1:8765/mcp", Tools: []string{"recall"}, AllRuns: true, Keeps: true,
		Auth: integrations.ToolAuth{Kind: integrations.SignInTemplate, Path: "agent_orchestrator/memory/ao-p-{project}", Field: "run.{agent}"}, Note: "seed note"}
	seed := integrations.ToolServerSave{Server: memo, By: b.System, KeepScope: true, KeepScheme: true, ToolClass: "read", ROStrategy: "no_writes", RequireTools: []string{"recall"}}
	if _, wrote, err := saveServer(t, b, seed); err != nil || !wrote {
		t.Fatalf("the seed's first write: %v %v", wrote, err)
	}
	if g := getServer(t, b, "memo"); !g.Seeded || g.By != "seed" || g.Classes["recall"] != "read" || g.Auth.Kind != integrations.SignInTemplate || !g.Scope.Global() {
		t.Fatalf("the seed's row: %+v", g)
	}
	seed.Server.Note = "seed note 2"
	if _, wrote, err := saveServer(t, b, seed); err != nil || !wrote || getServer(t, b, "memo").Note != "seed note 2" {
		t.Fatalf("the seed replaces its own row: %v %v", wrote, err)
	}
	mine := memo
	mine.Note = "the owner's"
	mine.Classes = map[string]string{"recall": "write"}
	mustSave(t, b, person(b, mine))
	if g := getServer(t, b, "memo"); g.Seeded || g.Note != "the owner's" || g.Classes["recall"] != "write" || g.Auth.Kind != integrations.SignInTemplate {
		t.Fatalf("the person's save: %+v", g)
	}
	seed.Server.Note = "seed note 3"
	if _, wrote, err := saveServer(t, b, seed); err != nil || wrote {
		t.Fatalf("the seed over a person's row: wrote %v, %v", wrote, err)
	}
	if g := getServer(t, b, "memo"); g.Note != "the owner's" {
		t.Fatalf("the seed overwrote the person's row: %q", g.Note)
	}
}

func toolServersScope(t *testing.T, b Backend) {
	demo := b.PutProject(t, "demo")
	pw := declare(t, b, integrations.NewCredential{Name: "site-pw", Scope: demo, Class: integrations.ClassTool, Fields: []string{"value"}})[0]
	// a row written with no scope said takes the project of its credential's folder (0727's trigger)
	cli := integrations.ToolServer{Name: "demo_site", Transport: integrations.TransportHTTP, URL: "http://127.0.0.1:8321/mcp", Auth: integrations.ToolAuth{Kind: integrations.SignInToken, Cred: pw.Name}}
	if _, _, err := saveServer(t, b, integrations.ToolServerSave{Server: cli, By: b.Actor, Person: true, KeepScope: true}); err != nil {
		t.Fatal(err)
	}
	if g := getServer(t, b, "demo_site"); g.Scope != demo {
		t.Fatalf("a new server with a project's credential: scope %+v, want %+v", g.Scope, demo)
	}
	// said: global; then not said again: kept
	cli.Scope = integrations.Scope{}
	cli.Auth = integrations.ToolAuth{Kind: integrations.SignInNone}
	mustSave(t, b, person(b, cli))
	if g := getServer(t, b, "demo_site"); !g.Scope.Global() {
		t.Fatalf("a scope said is saved: %+v", g.Scope)
	}
	cli.Scope = demo
	mustSave(t, b, person(b, cli))
	if _, _, err := saveServer(t, b, integrations.ToolServerSave{Server: integrations.ToolServer{Name: "demo_site", Transport: integrations.TransportHTTP, URL: "http://127.0.0.1:8321/mcp"}, By: b.Actor, Person: true, KeepScope: true}); err != nil {
		t.Fatal(err)
	}
	if g := getServer(t, b, "demo_site"); g.Scope != demo {
		t.Fatalf("a scope not said is kept: %+v", g.Scope)
	}
}

// The picker fix (design M3 §7.2, the regression of envs.go:452-466): a global server that project A's slot names is still offered to B; a project's own server only to that
// project; memory and an agent's own server as lines, never as ticks.
func toolServersChoices(t *testing.T, b Backend) {
	a, other := b.PutProject(t, "alpha"), b.PutProject(t, "beta")
	browser := b.PutServer(t, integrations.ToolServer{Name: "playwright", Transport: integrations.TransportStdio, Command: []string{"pw-mcp"}})
	own := mustSave(t, b, person(b, integrations.ToolServer{Name: "alpha_site", Transport: integrations.TransportHTTP, URL: "http://127.0.0.1:1/mcp", Scope: a}))
	b.PutServer(t, integrations.ToolServer{Name: "project_memory", Transport: integrations.TransportHTTP, URL: "http://127.0.0.1:2/mcp", AllRuns: true})
	b.PutServer(t, integrations.ToolServer{Name: "deputy_tools", Transport: integrations.TransportHTTP, URL: "http://127.0.0.1:3/mcp", OwnerAgent: "deputy"})
	b.UseServer(t, browser, integrations.UseSlot, a)
	pick := func(p string) integrations.ToolPicker {
		t.Helper()
		got, err := b.UoW.Read().ToolServers().Choices(bg, p)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for p, want := range map[string][]string{a.Project: {"alpha_site", "playwright"}, other.Project: {"playwright"}, "": {"playwright"}} {
		got := pick(p)
		if !slices.Equal(serverNames(got.Offered), want) {
			t.Errorf("project %q is offered %v, want %v", p, serverNames(got.Offered), want)
		}
		if !slices.Equal(serverNames(got.Always), []string{"project_memory"}) || !slices.Equal(serverNames(got.Owned), []string{"deputy_tools"}) {
			t.Errorf("project %q: always %v, owned %v", p, serverNames(got.Always), serverNames(got.Owned))
		}
	}
	if !pick(a.Project).Offers(own) || pick(other.Project).Offers(own) {
		t.Error("Offers disagrees with Offered")
	}
}

func toolServersUsedByCheckDrop(t *testing.T, b Backend) {
	demo := b.PutProject(t, "demo")
	srv := mustSave(t, b, person(b, integrations.ToolServer{Name: "held", Transport: integrations.TransportHTTP, URL: "http://127.0.0.1:1/mcp"}))
	s := getServer(t, b, "held")
	if len(s.UsedBy) != 0 || !s.LastCheck.At.IsZero() {
		t.Fatalf("a new server: %+v", s)
	}
	b.UseServer(t, s, integrations.UseEnvironment, demo)
	b.UseServer(t, s, integrations.UseSlot, demo)
	s = getServer(t, b, "held")
	var kinds []integrations.UseKind
	for _, u := range s.UsedBy {
		kinds = append(kinds, u.Kind)
		if u.Project != "demo" || u.Href == "" || u.Name == "" {
			t.Errorf("a use without its project, name or link: %+v", u)
		}
	}
	if !slices.Equal(kinds, []integrations.UseKind{integrations.UseEnvironment, integrations.UseSlot}) {
		t.Fatalf("UsedBy kinds %v", kinds)
	}
	at := time.Date(2026, 11, 18, 12, 30, 0, 0, time.UTC)
	err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		return r.ToolServers().RecordCheck(ctx, "held", integrations.Check{At: at, OK: false, Text: "does not answer"})
	})
	if err != nil {
		t.Fatal(err)
	}
	if c := getServer(t, b, "held").LastCheck; !c.At.Equal(at) || c.OK || c.Text != "does not answer" {
		t.Fatalf("the check read back: %+v", c)
	}
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error { return r.ToolServers().Drop(ctx, srv) }); err != nil {
		t.Fatal(err)
	}
	if _, err := b.UoW.Read().ToolServers().Get(bg, "held"); refusalCode(err) != 404 {
		t.Fatalf("a dropped server is still there: %v", err)
	}
}

func toolServersCarriers(t *testing.T, b Backend) {
	demo := b.PutProject(t, "demo")
	b.PutEnvTools(t, demo, []string{"playwright", "git"})
	got, err := b.UoW.Read().ToolServers().Carriers(bg, "playwright")
	if err != nil {
		t.Fatal(err)
	}
	carried := map[string]bool{}
	for _, c := range got {
		if c.Project != "" {
			carried[c.Project] = c.Carries
		}
	}
	if !carried["demo"] {
		t.Fatalf("demo's image carries playwright: %+v", got)
	}
	got, _ = b.UoW.Read().ToolServers().Carriers(bg, "pla")
	for _, c := range got {
		if c.Carries {
			t.Fatalf("a part of a name is not carried: %+v", c)
		}
	}
}
