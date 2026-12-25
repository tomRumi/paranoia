package provision_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"github.com/jackc/pgx/v5/pgxpool"
)

// gate is a broker whose MemoryEnsure does what the test says.
type gate struct {
	broker
	ensure func(context.Context, string) error
}

func (g *gate) MemoryEnsure(ctx context.Context, ns, scope string) error {
	if g.ensure != nil {
		return g.ensure(ctx, ns)
	}
	return g.broker.MemoryEnsure(ctx, ns, scope)
}

func memoryWorld(t *testing.T, connected bool) (*pgxpool.Pool, *provision.P, *gate) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	g := &gate{}
	p := &provision.P{DB: pool, Admin: g, Mount: "agent_orchestrator"}
	if connected {
		if err := p.Servers(ctx, "http://127.0.0.1:1/mcp"); err != nil {
			t.Fatal(err)
		}
	}
	if failed := p.Project(ctx, "demo"); len(failed) > 0 {
		t.Fatal(failed)
	}
	return pool, p, g
}

// rows are the live memory token rows as id:name, so a changed or replaced row shows.
func rows(t *testing.T, pool *pgxpool.Pool) string {
	var s string
	if err := pool.QueryRow(context.Background(), `SELECT coalesce(string_agg(id||':'||name, ' ' ORDER BY name),'') FROM ao.secret_refs WHERE removed_at IS NULL AND name LIKE 'memory/%'`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func addAgent(t *testing.T, pool *pgxpool.Pool, name string) {
	if _, err := pool.Exec(context.Background(), `WITH a AS (INSERT INTO ao.actors(kind,name) VALUES ('agent',$1) RETURNING id) INSERT INTO ao.agents(id,name,move_role) SELECT id,$1,'engineer' FROM a`, name); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteMakesWhatIsMissingAndLeavesTheRest(t *testing.T) {
	ctx := context.Background()
	pool, p, _ := memoryWorld(t, true)
	if err := p.Complete(ctx); err != nil {
		t.Fatal(err)
	}
	before := rows(t, pool)
	addAgent(t, pool, "scout")
	lacks, err := p.Missing(ctx)
	var projects int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.projects WHERE archived_at IS NULL`).Scan(&projects)
	if err != nil || len(lacks) != 1+projects {
		t.Fatalf("a new agent lacks its notebook and its token in every project: %v %v", lacks, err)
	}
	p.AfterSave(ctx)
	after := rows(t, pool)
	for _, row := range strings.Fields(before) {
		if !strings.Contains(" "+after+" ", " "+row+" ") {
			t.Errorf("an existing token row changed: %s", row)
		}
	}
	for _, want := range []string{"memory/ao-a-scout/agent", "memory/ao-p-demo/run.scout"} {
		if !strings.Contains(after, want) {
			t.Errorf("no token %s", want)
		}
	}
}

func TestAFailedPassLeavesNoRowThatClaimsAToken(t *testing.T) {
	pool, p, g := memoryWorld(t, true)
	if err := p.Complete(context.Background()); err != nil {
		t.Fatal(err)
	}
	addAgent(t, pool, "scout")
	before := rows(t, pool)
	g.ensure = func(context.Context, string) error { return errors.New("the vault did not answer") }
	if err := p.Complete(context.Background()); err == nil || rows(t, pool) != before {
		t.Fatalf("a failed pass must say so and leave no row: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background()) // the save's time runs out while the broker works
	g.ensure = func(context.Context, string) error { cancel(); return ctx.Err() }
	if err := p.Complete(ctx); err == nil || rows(t, pool) != before {
		t.Fatalf("a cancelled pass must remove its rows all the same: %v", err)
	}
}

// Two saves at once, the first failing: without one pass at a time the first would remove the row the second relies on.
func TestTwoSavesOneFailing(t *testing.T) {
	ctx := context.Background()
	pool, p, g := memoryWorld(t, true)
	if err := p.Complete(ctx); err != nil {
		t.Fatal(err)
	}
	addAgent(t, pool, "scout")
	var mu sync.Mutex
	calls := 0
	inside, release := make(chan struct{}), make(chan struct{})
	g.ensure = func(context.Context, string) error {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			close(inside)
			<-release
			return errors.New("the vault did not answer")
		}
		return nil
	}
	a, b := make(chan error), make(chan error)
	go func() { a <- p.Namespace(ctx, "agent", "ao-a-scout", "scout") }()
	<-inside
	go func() { b <- p.Namespace(ctx, "agent", "ao-a-scout", "scout") }()
	close(release)
	if err := <-a; err == nil {
		t.Fatal("the first save was to fail")
	}
	if err := <-b; err != nil {
		t.Fatal(err)
	}
	if got := rows(t, pool); !strings.Contains(got, "memory/ao-a-scout/agent") || !strings.Contains(got, "memory/ao-p-demo/run.scout") {
		t.Fatalf("the second save's tokens are gone: %s", got)
	}
}

func TestWhatAProjectAndAnAgentLack(t *testing.T) {
	ctx := context.Background()
	pool, p, _ := memoryWorld(t, true)
	if err := p.Complete(ctx); err != nil {
		t.Fatal(err)
	}
	if f, err := p.ProjectLacks(ctx, "demo"); err != nil || len(f) != 0 {
		t.Fatalf("nothing is missing: %v %v", f, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM ao.secret_refs WHERE name='memory/ao-p-demo/run.engineer'`); err != nil {
		t.Fatal(err)
	}
	f, err := p.ProjectLacks(ctx, "demo")
	if err != nil || len(f) != 1 || !f[0].Button || !strings.Contains(f[0].Text, "engineer") || f[0].Href != "/projects/demo#memory-tokens" {
		t.Fatalf("the workflow's agent without a token: %+v %v", f, err)
	}
	if a, err := p.AgentLacks(ctx, "engineer"); err != nil || len(a) != 1 || !strings.Contains(a[0].Text, "project demo") {
		t.Fatalf("the agent's page: %+v %v", a, err)
	}
	long := strings.Repeat("a", 36)
	if err := p.CheckName(ctx, long); err == nil || p.NameLimit(ctx, 40) != 35 {
		t.Fatalf("36 characters have no notebook: %v", err)
	}
	addAgent(t, pool, long)
	a, err := p.AgentLacks(ctx, long)
	if err != nil || len(a) != 2 || a[1].Button || !strings.Contains(a[1].Text, "Make a copy under a shorter name") {
		t.Fatalf("an older long name is told the remedy: %+v %v", a, err)
	}
	if err := p.Complete(ctx); err != nil {
		t.Fatalf("a long name must not fail the pass: %v", err)
	}
	if a, _ := p.AgentLacks(ctx, long); len(a) != 1 || a[0].Button {
		t.Fatalf("its project token is made, the notebook stays a matter of its name: %+v", a)
	}
}

func TestWithoutAMemoryServiceNothingIsAskedOrSaid(t *testing.T) {
	ctx := context.Background()
	pool, p, _ := memoryWorld(t, false)
	addAgent(t, pool, "scout")
	before := rows(t, pool)
	p.AfterSave(ctx)
	f, err := p.ProjectLacks(ctx, "demo")
	a, err2 := p.AgentLacks(ctx, "scout")
	if err != nil || err2 != nil || len(f)+len(a) != 0 || rows(t, pool) != before {
		t.Fatalf("nothing changes without a memory service: %v %v %v %v", f, a, err, err2)
	}
	if err := p.CheckName(ctx, strings.Repeat("a", 40)); err != nil || p.NameLimit(ctx, 40) != 40 {
		t.Fatalf("40 characters stay accepted: %v", err)
	}
}
