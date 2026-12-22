package memfake

import (
	"context"
	"reflect"
	"testing"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

// The target cases of RunContract (migration 0740): a project's targets, each with the tool server it is reached by.

func addTarget(t *testing.T, b Backend, project, name string, may bool, server int64) (integrations.Target, error) {
	t.Helper()
	var got integrations.Target
	err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) (err error) {
		got, err = r.Targets().Add(ctx, project, name, may, server)
		return err
	})
	return got, err
}

func dropTarget(t *testing.T, b Backend, id int64) {
	t.Helper()
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error { return r.Targets().Drop(ctx, id) }); err != nil {
		t.Fatal(err)
	}
}

func targetsAddListUpdateDrop(t *testing.T, b Backend) {
	sc := b.PutProject(t, "demo")
	b.PutProject(t, "other")
	site := mustSave(t, b, person(b, integrations.ToolServer{Name: "demo_site", Transport: integrations.TransportHTTP, URL: "https://preview.example.org/mcp", Scope: sc, Auth: integrations.ToolAuth{Kind: integrations.SignInNone}}))
	live := mustSave(t, b, person(b, integrations.ToolServer{Name: "demo_live", Transport: integrations.TransportHTTP, URL: "https://www.example.org/mcp", Scope: sc, Auth: integrations.ToolAuth{Kind: integrations.SignInNone}}))
	if l, err := b.UoW.Read().Targets().List(bg, "demo"); err != nil || len(l) != 0 {
		t.Fatalf("a project with none: %+v %v", l, err)
	}
	if _, err := b.UoW.Read().Targets().List(bg, "nobody"); refusalCode(err) != 404 {
		t.Fatalf("a project that is not there: %v", err)
	}
	preview, err := addTarget(t, b, "demo", "preview", true, site)
	if err != nil || preview.ID == 0 || preview.Server.ID != site || preview.Server.Name != "demo_site" || !preview.MayChange || preview.Project != "demo" {
		t.Fatalf("Add: %+v %v", preview, err)
	}
	if _, err := addTarget(t, b, "demo", "preview", false, live); refusalCode(err) != 422 {
		t.Fatalf("the same name twice: %v", err)
	}
	if _, err := addTarget(t, b, "other", "preview", false, live); err != nil { // the name is unique per project
		t.Fatalf("the same name in another project: %v", err)
	}
	if _, err := addTarget(t, b, "demo", "twin", false, site); refusalCode(err) != 422 { // one target per tool server in a project
		t.Fatalf("a second target on the same server: %v", err)
	}
	prod, err := addTarget(t, b, "demo", "live", false, live)
	if err != nil {
		t.Fatal(err)
	}
	l, _ := b.UoW.Read().Targets().List(bg, "demo")
	if len(l) != 2 || l[0].Name != "live" || l[1].Name != "preview" || l[0].MayChange {
		t.Fatalf("List by name: %+v", l)
	}
	if g, err := b.UoW.Read().Targets().Get(bg, "demo", "preview"); err != nil || g.ID != preview.ID {
		t.Fatalf("Get: %+v %v", g, err)
	}
	if _, err := b.UoW.Read().Targets().Get(bg, "demo", "nope"); refusalCode(err) != 404 {
		t.Fatalf("Get of a missing one: %v", err)
	}
	upd := func(id int64, name string, may bool) error {
		return b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
			return r.Targets().Update(ctx, id, name, may)
		})
	}
	if err := upd(preview.ID, "live", true); refusalCode(err) != 422 {
		t.Fatalf("Update to a name another target has: %v", err)
	}
	if err := upd(preview.ID, "stage", false); err != nil {
		t.Fatal(err)
	}
	if g, _ := b.UoW.Read().Targets().Get(bg, "demo", "stage"); g.MayChange {
		t.Fatalf("Update: %+v", g)
	}
	// a Drop is a tombstone: it is in no list, and its name may be used again
	dropTarget(t, b, prod.ID)
	if l, _ := b.UoW.Read().Targets().List(bg, "demo"); len(l) != 1 || l[0].Name != "stage" {
		t.Fatalf("after Drop: %+v", l)
	}
	if again, err := addTarget(t, b, "demo", "live", true, live); err != nil || again.ID == prod.ID {
		t.Fatalf("the name again: %+v %v", again, err)
	}
	if err := upd(prod.ID, "x", true); refusalCode(err) != 404 {
		t.Fatalf("Update of a removed one: %v", err)
	}
	if err := b.UoW.Read().Targets().Drop(bg, prod.ID); err == nil {
		t.Fatal("a write through Read")
	}
}

func targetsPlanInputsAndUses(t *testing.T, b Backend) {
	sc := b.PutProject(t, "demo")
	b.PutWorkflow(t, "demo", []environment.WorkflowNode{{ID: "n1", Name: "Build", Agent: "engineer", Mode: "rw", Slots: []string{"target"}}})
	b.PutAgentRole(t, environment.AgentRole{Name: "engineer", Harness: "h-t", HarnessVersion: "1", Proven: true, Provider: "p-t", Model: "m1"})
	site := mustSave(t, b, person(b, integrations.ToolServer{Name: "demo_site", Transport: integrations.TransportHTTP, URL: "https://preview.example.org:8443/mcp", Scope: sc, Auth: integrations.ToolAuth{Kind: integrations.SignInNone}}))
	live := mustSave(t, b, person(b, integrations.ToolServer{Name: "demo_live", Transport: integrations.TransportHTTP, URL: "https://www.example.org/mcp", Scope: sc, Auth: integrations.ToolAuth{Kind: integrations.SignInNone}}))
	st, err := addTarget(t, b, "demo", "preview", true, site)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := addTarget(t, b, "demo", "live", false, live); err != nil {
		t.Fatal(err)
	}
	// the server is used by its target (and a use of the old kind, the slot, is not counted twice when targets answer it)
	if s := getServer(t, b, "demo_site"); len(s.UsedBy) != 1 || s.UsedBy[0].Kind != integrations.UseTarget || s.UsedBy[0].Name != "preview" || s.UsedBy[0].Project != "demo" {
		t.Fatalf("uses of the server: %+v", s.UsedBy)
	}
	in, err := b.UoW.Read().Environments().PlanInputs(bg, "demo", "n1")
	if err != nil {
		t.Fatal(err)
	}
	want := []environment.Target{{Name: "live", Server: live, Address: "https://www.example.org/mcp"}, {Name: "preview", Server: site, MayChange: true, Address: "https://preview.example.org:8443/mcp"}}
	if !reflect.DeepEqual(in.Targets, want) {
		t.Fatalf("plan inputs' targets:\n got %+v\nwant %+v", in.Targets, want)
	}
	p := environment.Compose(in)
	if !reflect.DeepEqual(p.Targets, []environment.TargetUse{{ID: live, Name: "live", Access: "ro"}, {ID: site, Name: "preview", Access: "rw"}}) || p.Problem(environment.ProblemSlot) != nil {
		t.Fatalf("plan: %+v %+v", p.Targets, p.Problems)
	}
	// a removed target is no longer in the plan
	dropTarget(t, b, st.ID)
	in, _ = b.UoW.Read().Environments().PlanInputs(bg, "demo", "n1")
	if len(in.Targets) != 1 || in.Targets[0].Name != "live" {
		t.Fatalf("after Drop: %+v", in.Targets)
	}
	if s := getServer(t, b, "demo_site"); len(s.UsedBy) != 0 {
		t.Fatalf("uses after Drop: %+v", s.UsedBy)
	}
}
