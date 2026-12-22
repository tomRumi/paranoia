package provision_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/store"
)

// calls records every call to the broker, whatever it is.
type calls struct {
	mu sync.Mutex
	n  []string
}

func (c *calls) add(s string) { c.mu.Lock(); c.n = append(c.n, s); c.mu.Unlock() }
func (c *calls) MemoryEnsure(_ context.Context, ns, scope string) error {
	c.add("ensure " + ns)
	return nil
}
func (c *calls) SecretExists(_ context.Context, p string) (bool, error) {
	c.add("exists " + p)
	return false, nil
}
func (c *calls) WriteSecret(_ context.Context, p, _ string) error { c.add("write " + p); return nil }

// A2.9: a project that is archived, or half deleted (a purge step is recorded), is not provisioned again: Project would bring back the vault entry and the memory namespace the delete
// removed. A slug that is taken is refused in words by Create, not answered as a success that did nothing.
func TestAnArchivedOrHalfDeletedProjectIsNotProvisionedAgain(t *testing.T) {
	ctx, pool, by := seeded(t)
	b := &calls{}
	p := &provision.P{DB: pool, Admin: b, Mount: "agent_orchestrator"}
	if err := provision.Archive(ctx, pool, "demo", by); err != nil {
		t.Fatal(err)
	}
	var id int64
	pool.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug='demo'`).Scan(&id)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.project_provision(project_id, step, status, detail) VALUES ($1,'purge_vault','ok','removed')`, id); err != nil {
		t.Fatal(err)
	}
	if failed := p.Project(ctx, "demo"); len(failed) != 1 || !strings.Contains(failed[0], "archived or being deleted") {
		t.Fatalf("Project of a half-deleted project: %v", failed)
	}
	failed, err := p.Create(ctx, provision.New{Slug: "demo", Prefix: "NEWD", Workflow: "software", Kind: "software"}, by)
	if err == nil || !strings.Contains(err.Error(), "exists already") || len(failed) != 0 {
		t.Fatalf("Create with a taken slug: %v %v", failed, err)
	}
	if len(b.n) != 0 {
		t.Fatalf("the broker was called for a project that is gone: %v", b.n)
	}
	var steps int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.project_provision WHERE project_id=$1 AND step IN ('memory','vault')`, id).Scan(&steps)
	if steps != 0 {
		t.Fatalf("%d provisioning steps were recorded for it", steps)
	}
}

// `ao provision` is safe to run again on a live project (an interrupted creation, a lost token file): Ensure finishes the steps again through the broker and reports complete, where Create
// refuses the taken slug. On an archived project it is refused like Project.
func TestEnsureFinishesALiveProjectAgainAndCreateRefusesItsSlug(t *testing.T) {
	ctx, pool, by := seeded(t)
	b := &calls{}
	p := &provision.P{DB: pool, Admin: b, Mount: "agent_orchestrator"}
	in := provision.New{Slug: "demo", Prefix: "NEWD", Workflow: "software", Kind: "software"}
	if failed, err := p.Ensure(ctx, in, by); err != nil || len(failed) != 0 {
		t.Fatalf("Ensure on a live project: %v %v", failed, err)
	}
	if len(b.n) == 0 {
		t.Fatal("the re-run asked the broker for nothing: a lost token file would not come back")
	}
	if _, err := p.Create(ctx, in, by); err == nil || !strings.Contains(err.Error(), "exists already") {
		t.Fatalf("Create on a live slug: %v", err)
	}
	if err := provision.Archive(ctx, pool, "demo", by); err != nil {
		t.Fatal(err)
	}
	if failed, err := p.Ensure(ctx, in, by); err != nil || len(failed) != 1 || !strings.Contains(failed[0], "archived or being deleted") {
		t.Fatalf("Ensure on an archived project: %v %v", failed, err)
	}
}

// Paranoia works without a memory service (owner, 2026-12-17): where none is connected (no project_memory server row, which `ao memory seed` makes when it is), a project is
// complete without the memory step and the broker is not asked for a namespace. Once memory is connected, the same project gets its namespace.
func TestAProjectIsCompleteWithoutMemoryWhereNoneIsConnected(t *testing.T) {
	ctx, pool, _ := seeded(t)
	b := &calls{}
	p := &provision.P{DB: pool, Admin: b, Mount: "agent_orchestrator"}
	if failed := p.Project(ctx, "demo"); len(failed) != 0 {
		t.Fatalf("no memory connected: %v", failed)
	}
	for _, c := range b.n {
		if strings.HasPrefix(c, "ensure ") {
			t.Fatalf("the broker was asked for a namespace with no memory connected: %v", b.n)
		}
	}
	var steps int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.project_provision v JOIN ao.projects p ON p.id=v.project_id WHERE p.slug='demo' AND v.step='memory'`).Scan(&steps)
	if steps != 0 {
		t.Fatalf("a memory step was recorded with no memory connected")
	}
	// the plan page and the project page read the same list of steps: with no memory, the vault folder alone makes the project complete
	var id int64
	pool.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug='demo'`).Scan(&id)
	if got := store.ProjectSteps(ctx, pool); strings.Join(got, ",") != "vault" {
		t.Fatalf("steps with no memory: %v", got)
	}
	if inc, err := store.ProjectIncomplete(ctx, pool, id); err != nil || inc {
		t.Fatalf("no memory, vault made: incomplete=%v %v", inc, err)
	}
	if err := p.Servers(ctx, "http://127.0.0.1:1/mcp"); err != nil {
		t.Fatal(err)
	}
	if failed := p.Project(ctx, "demo"); len(failed) != 0 || !strings.Contains(strings.Join(b.n, " "), "ensure ao-p-demo") {
		t.Fatalf("memory connected: failed %v, calls %v", failed, b.n)
	}
	if got := store.ProjectSteps(ctx, pool); strings.Join(got, ",") != "memory,vault" {
		t.Fatalf("steps with memory: %v", got)
	}
	if inc, _ := store.ProjectIncomplete(ctx, pool, id); inc {
		t.Fatal("memory connected and both steps made: complete")
	}
}
