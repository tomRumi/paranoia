package integrations_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/service/integrations/memfake"
)

func newTargets(t *testing.T) (*memfake.Store, *integrations.Targets, *integrations.ToolServers, *fakeChecker) {
	s, tools, _, ch := newTools(t)
	s.PutProject("demo")
	s.PutProject("other")
	return s, &integrations.Targets{UoW: s, Servers: tools}, tools, ch
}

func previewForm(name string, may bool) domain.TargetSave {
	return domain.TargetSave{Name: name, MayChange: may, Server: domain.ToolServer{URL: "https://preview.example.org/mcp", Auth: domain.ToolAuth{Kind: domain.SignInNone}}}
}

// Add makes the target and its MCP server in one unit: the server is the project's own (the Tool servers list shows it as the project's, with the target as its use), and one history row says it.
func TestAddATargetMakesItsProjectScopedServerInOneUnit(t *testing.T) {
	s, svc, tools, _ := newTargets(t)
	got, err := svc.Add(ctx, 1, "demo", previewForm("preview", true))
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "preview" || !got.MayChange || got.Server.Name != "demo_preview" || got.Server.Scope.Project != "demo" || got.Server.URL != "https://preview.example.org/mcp" {
		t.Fatalf("target: %+v", got)
	}
	srv, err := tools.Get(ctx, "demo_preview")
	if err != nil || len(srv.UsedBy) != 1 || srv.UsedBy[0].Kind != domain.UseTarget || srv.UsedBy[0].Project != "demo" || srv.UsedBy[0].Name != "preview" {
		t.Fatalf("the server's uses: %+v %v", srv.UsedBy, err)
	}
	if h, _ := s.Read().History().Recent(ctx, 3); len(h) < 2 || h[0].Action != "target.added" || h[0].Link != "/projects/demo/targets" || h[1].Action != "toolserver.added" {
		t.Fatalf("history: %+v", h)
	}
	if l, _ := svc.List(ctx, "other"); len(l) != 0 {
		t.Fatalf("another project's list: %+v", l)
	}
}

func TestAddATargetRefusesInWordsAndWritesNothing(t *testing.T) {
	s, svc, tools, _ := newTargets(t)
	if _, err := svc.Add(ctx, 1, "demo", previewForm("preview", true)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		in   domain.TargetSave
		want string
		code int
	}{
		{"a name that is not one", previewForm("Preview Site", true), "lower case", 422},
		{"the same name twice", previewForm("preview", false), "exists already", 422},
		{"an address on the never list", func() domain.TargetSave {
			f := previewForm("real", true)
			f.Server.URL = "https://www.real-site.example/mcp"
			return f
		}(), "never list", 422},
		{"an address that is none", func() domain.TargetSave { f := previewForm("bad", true); f.Server.URL = "preview"; return f }(), "http://", 422},
	} {
		before, _ := tools.List(ctx)
		_, err := svc.Add(ctx, 1, "demo", c.in)
		if err == nil || !strings.Contains(err.Error(), c.want) || integrations.Code(err) != c.code {
			t.Errorf("%s: %v", c.name, err)
		}
		if after, _ := tools.List(ctx); len(after) != len(before) {
			t.Errorf("%s left a server behind", c.name)
		}
	}
	if l, _ := svc.List(ctx, "demo"); len(l) != 1 {
		t.Fatalf("targets: %+v", l)
	}
	// a target that cannot be written leaves no server: the unit is one
	s.PutProject("full")
	if _, err := svc.Add(ctx, 1, "nobody", previewForm("x", true)); err == nil {
		t.Fatal("a project that is not there")
	}
	if _, err := tools.Get(ctx, "nobody_x"); err == nil {
		t.Fatal("a server was left behind")
	}
}

func TestSaveATargetEditsItAndItsServerTogether(t *testing.T) {
	_, svc, tools, _ := newTargets(t)
	if _, err := svc.Add(ctx, 1, "demo", previewForm("preview", true)); err != nil {
		t.Fatal(err)
	}
	f := previewForm("stage", false)
	f.Server.URL = "https://stage.example.org/mcp"
	if err := svc.Save(ctx, 1, "demo", "preview", f); err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, "demo", "stage")
	if err != nil || got.MayChange || got.Server.URL != "https://stage.example.org/mcp" || got.Server.Name != "demo_preview" {
		t.Fatalf("saved: %+v %v", got, err)
	}
	if _, err := svc.Get(ctx, "demo", "preview"); integrations.Code(err) != 404 {
		t.Fatalf("the old name: %v", err)
	}
	if s, _ := tools.Get(ctx, "demo_preview"); s.URL != "https://stage.example.org/mcp" {
		t.Fatalf("server: %+v", s)
	}
	f.Server.URL = "nonsense"
	if err := svc.Save(ctx, 1, "demo", "stage", f); err == nil {
		t.Fatal("a bad address saved")
	}
}

func TestCheckATargetChecksItsServerWithTheProjectsCredential(t *testing.T) {
	_, svc, _, ch := newTargets(t)
	if _, err := svc.Add(ctx, 1, "demo", previewForm("preview", true)); err != nil {
		t.Fatal(err)
	}
	c, err := svc.Check(ctx, "demo", "preview")
	if err != nil || !c.Check.OK || strings.Join(ch.asked, ",") != "demo_preview@demo" {
		t.Fatalf("check: %+v %v asked %v", c, err, ch.asked)
	}
	if got, _ := svc.Get(ctx, "demo", "preview"); got.Server.LastCheck.At.IsZero() || !got.Server.LastCheck.OK {
		t.Fatalf("the check is recorded on the server: %+v", got.Server.LastCheck)
	}
}

// Remove takes the target as a tombstone and its own server with it; a run that is going with the target refuses it, naming the run; a name may be used again.
func TestRemoveATarget(t *testing.T) {
	s, svc, tools, _ := newTargets(t)
	if _, err := svc.Add(ctx, 1, "demo", previewForm("preview", true)); err != nil {
		t.Fatal(err)
	}
	s.PutTargetRun("demo", "preview", "demo-1-build")
	p, err := svc.Removal(ctx, "demo", "preview")
	if err != nil || len(p.Live) != 1 || p.Live[0].Name != "demo-1-build" {
		t.Fatalf("plan: %+v %v", p, err)
	}
	var cr *domain.CannotRemove
	if err := svc.Remove(ctx, 1, "demo", "preview"); !errors.As(err, &cr) {
		t.Fatalf("a live run did not refuse: %v", err)
	}
	if l, _ := svc.List(ctx, "demo"); len(l) != 1 {
		t.Fatal("a refused Remove removed it")
	}
	s2, svc2, tools2, _ := newTargets(t)
	if _, err := svc2.Add(ctx, 1, "demo", previewForm("preview", true)); err != nil {
		t.Fatal(err)
	}
	if err := svc2.Remove(ctx, 1, "demo", "preview"); err != nil {
		t.Fatal(err)
	}
	if l, _ := svc2.List(ctx, "demo"); len(l) != 0 {
		t.Fatalf("still listed: %+v", l)
	}
	if _, err := tools2.Get(ctx, "demo_preview"); err == nil {
		t.Fatal("its own server is still there")
	}
	if h, _ := s2.Read().History().Recent(ctx, 1); len(h) != 1 || h[0].Action != "target.removed" || !strings.Contains(h[0].Summary, "removed too") {
		t.Fatalf("history: %+v", h)
	}
	if _, err := svc2.Add(ctx, 1, "demo", previewForm("preview", false)); err != nil {
		t.Fatalf("the name again: %v", err)
	}
	_ = tools
}

// A server that two projects use stays when one project's target goes; and removing a tool server releases the targets that name it (they are removed with it).
func TestRemovingAToolServerReleasesItsTargets(t *testing.T) {
	_, svc, tools, _ := newTargets(t)
	if _, err := svc.Add(ctx, 1, "demo", previewForm("preview", true)); err != nil {
		t.Fatal(err)
	}
	p, err := tools.Removal(ctx, "demo_preview")
	if err != nil || len(p.Holders) != 1 || p.Holders[0].Kind != domain.UseTarget || !p.Holders[0].Releasable {
		t.Fatalf("holders: %+v %v", p.Holders, err)
	}
	if err := tools.Remove(ctx, 1, "demo_preview"); err != nil {
		t.Fatal(err)
	}
	if l, _ := svc.List(ctx, "demo"); len(l) != 0 {
		t.Fatalf("the target stayed: %+v", l)
	}
}

// Save edits the address and sign-in only of the target's own project-scoped server: for a shared server it refuses them, naming its Tool servers page, and still takes the target's own fields.
func TestSaveATargetOfASharedServerDoesNotEditTheServer(t *testing.T) {
	s, svc, tools, _ := newTargets(t)
	shared := s.PutServer(domain.ToolServer{Name: "shared_site", Transport: domain.TransportHTTP, URL: "https://shared.example.org/mcp"})
	if err := s.Do(ctx, func(c context.Context, r domain.Repos) error {
		_, err := r.Targets().Add(c, "demo", "shared", true, shared.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f := domain.TargetSave{Name: "shared", MayChange: true, Server: domain.ToolServer{URL: "https://elsewhere.example.org/mcp", Auth: domain.ToolAuth{Kind: domain.SignInNone}}}
	if err := svc.Save(ctx, 1, "demo", "shared", f); err == nil || integrations.Code(err) != 422 || !strings.Contains(err.Error(), "/integrations/tools/shared_site") {
		t.Fatalf("the shared server's address: %v", err)
	}
	f.Server.URL = "https://shared.example.org/mcp"
	f.MayChange = false
	if err := svc.Save(ctx, 1, "demo", "shared", f); err != nil {
		t.Fatalf("the target's own fields: %v", err)
	}
	if got, _ := tools.Get(ctx, "shared_site"); got.URL != "https://shared.example.org/mcp" {
		t.Fatalf("the shared server was written: %+v", got)
	}
	if got, _ := svc.Get(ctx, "demo", "shared"); got.MayChange {
		t.Fatal("may change was not saved")
	}
}

// A server started inside the run cannot be held to read-only (the broker serves HTTP servers only), so such a target cannot be "only read it".
func TestAStdioTargetCannotBeOnlyRead(t *testing.T) {
	s, svc, _, _ := newTargets(t)
	b := s.PutServer(domain.ToolServer{Name: "browser", Transport: domain.TransportStdio, Command: []string{"npx", "browser"}})
	if err := s.Do(ctx, func(c context.Context, r domain.Repos) error {
		_, err := r.Targets().Add(c, "demo", "browser", true, b.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f := domain.TargetSave{Name: "browser", MayChange: false, Server: domain.ToolServer{Auth: domain.ToolAuth{Kind: domain.SignInNone}}}
	if err := svc.Save(ctx, 1, "demo", "browser", f); err == nil || integrations.Code(err) != 422 || !strings.Contains(err.Error(), "inside the run") {
		t.Fatalf("a stdio target saved as only read: %v", err)
	}
}

// What agents may do on a target, and its name, are not changed while any run of the project is going (a run in starting has no plan yet); the target's other fields are.
func TestAMayChangeOrANameIsNotChangedUnderALiveRun(t *testing.T) {
	s, svc, _, _ := newTargets(t)
	if _, err := svc.Add(ctx, 1, "demo", previewForm("preview", true)); err != nil {
		t.Fatal(err)
	}
	s.PutTargetRun("demo", "elsewhere", "demo-4-build") // a run of the project that names no target: still a live run
	f := previewForm("preview", false)
	if err := svc.Save(ctx, 1, "demo", "preview", f); err == nil || integrations.Code(err) != 409 || !strings.Contains(err.Error(), "demo-4-build") {
		t.Fatalf("may change under a live run: %v", err)
	}
	f = previewForm("renamed", true)
	if err := svc.Save(ctx, 1, "demo", "preview", f); err == nil || integrations.Code(err) != 409 {
		t.Fatalf("a rename under a live run: %v", err)
	}
	f = previewForm("preview", true)
	f.Server.URL = "https://moved.example.org/mcp"
	if err := svc.Save(ctx, 1, "demo", "preview", f); err != nil {
		t.Fatalf("an address under a live run: %v", err)
	}
}
