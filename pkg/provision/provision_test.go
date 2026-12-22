package provision_test

import (
	"context"
	"sort"
	"strings"
	"sync"
	"testing"

	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// broker records what provisioning asked of it.
type broker struct {
	mu      sync.Mutex
	ensured []string
}

func (b *broker) MemoryEnsure(_ context.Context, ns, scope string) error {
	b.mu.Lock()
	b.ensured = append(b.ensured, ns+"/"+scope)
	b.mu.Unlock()
	return nil
}
func (*broker) SecretExists(context.Context, string) (bool, error) { return true, nil }
func (*broker) WriteSecret(context.Context, string, string) error  { return nil }

// D2 (M7.0): every agent has its own staged token in every project, so hms names the author of each note. A project gets one per agent; an agent added later gets one in every
// project, and the token of each is minted again by the broker for that project (MemoryEnsure); an agent's namespace and the shared one get no per-agent token.
func TestEveryAgentHasItsOwnTokenInEveryProject(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	b := &broker{}
	p := &provision.P{DB: pool, Admin: b, Mount: "agent_orchestrator"}
	if err := p.Servers(ctx, "http://127.0.0.1:1/mcp"); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"demo", "second"} {
		if failed := p.Project(ctx, slug); len(failed) > 0 {
			t.Fatalf("%s: %v", slug, failed)
		}
	}
	fields := func(ns string) string {
		rows, err := pool.Query(ctx, `SELECT bao_field FROM ao.secret_refs WHERE bao_path=$1 ORDER BY bao_field`, memory.SecretPath("agent_orchestrator", ns))
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var f []string
		for rows.Next() {
			var s string
			rows.Scan(&s)
			f = append(f, s)
		}
		return strings.Join(f, ",")
	}
	runTokens := func() string { // every agent of the database (the seed's and the migrations' ones such as deputy-owner): the set the rule is judged against, not a list written here
		rows, err := pool.Query(ctx, `SELECT 'run.'||name FROM ao.agents ORDER BY name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		f := []string{"admin"}
		for rows.Next() {
			var s string
			rows.Scan(&s)
			f = append(f, s)
		}
		sort.Strings(f)
		return strings.Join(f, ",")
	}
	all := runTokens()
	for _, ns := range []string{"ao-p-demo", "ao-p-second"} {
		if got := fields(ns); got != all {
			t.Errorf("%s holds the tokens %q, want %q", ns, got, all)
		}
	}
	// the three memory servers are ordinary rows (migration 0101): the credential is a template over the project and the agent, and the tools a run is shown are the row's list
	for name, want := range map[string]string{"project_memory": "agent_orchestrator/memory/ao-p-{project}#run.{agent}#recall,learn", "agent_memory": "agent_orchestrator/memory/ao-a-{agent}#agent#recall,learn,retire", "shared_memory": "agent_orchestrator/memory/ao-shared#read#recall"} {
		var path, field, tools string
		var all, keeps bool
		if err := pool.QueryRow(ctx, `SELECT cred_path, cred_field, array_to_string(tools,','), all_runs, keeps FROM ao.mcp_servers WHERE name=$1`, name).Scan(&path, &field, &tools, &all, &keeps); err != nil {
			t.Fatal(name, err)
		}
		if got := path + "#" + field + "#" + tools; got != want || !all || !keeps {
			t.Errorf("%s: %q all_runs=%v keeps=%v, want %q", name, got, all, keeps, want)
		}
	}

	// a new agent: its notebook, and its token in every project
	var scout int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('agent','scout') RETURNING id`).Scan(&scout)
	pool.Exec(ctx, `INSERT INTO ao.agents(id,name,move_role) VALUES ($1,'scout','engineer')`, scout)
	b.ensured = nil
	if err := p.Namespace(ctx, "agent", "ao-a-scout", "scout"); err != nil {
		t.Fatal(err)
	}
	for _, ns := range []string{"ao-p-demo", "ao-p-second"} {
		if got, want := fields(ns), runTokens(); got != want || !strings.Contains(got, "run.scout") {
			t.Errorf("after adding scout, %s holds %q, want %q", ns, got, want)
		}
	}
	sort.Strings(b.ensured)
	if got := strings.Join(b.ensured, " "); got != "ao-a-scout/agent ao-p-demo/project ao-p-second/project" {
		t.Errorf("adding an agent asked the broker for %q: its notebook, then every project's tokens again", got)
	}
	if got := fields("ao-a-scout"); got != "admin,agent" {
		t.Errorf("the agent's notebook holds %q", got)
	}

	// and the reverse: a project made after the agent has its token too
	dbtest.Project(t, ctx, pool, "skeleton", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) SELECT 'third','THI','software',id FROM ao.workflows WHERE slug='skeleton' RETURNING id`)
	if failed := p.Project(ctx, "third"); len(failed) > 0 {
		t.Fatal(failed)
	}
	if got := fields("ao-p-third"); !strings.Contains(got, "run.scout") || !strings.Contains(got, "run.engineer") {
		t.Errorf("a new project holds %q", got)
	}
	// an archived agent gets no token in a new project
	pool.Exec(ctx, `UPDATE ao.agents SET archived_at=now() WHERE name='scout'`)
	dbtest.Project(t, ctx, pool, "skeleton", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) SELECT 'fourth','FOU','software',id FROM ao.workflows WHERE slug='skeleton' RETURNING id`)
	p.Project(ctx, "fourth")
	if got := fields("ao-p-fourth"); strings.Contains(got, "run.scout") {
		t.Errorf("an archived agent was given a token: %q", got)
	}
}

// A project whose workflow has a tester is created stopped when it declares no evidence kind: the same check as the turn-on (wfbind), so creation is no way round it. The history says why
// in the sentence of pkg/proof.
func TestAProjectWithATesterAndNoEvidenceKindIsCreatedStopped(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	p := &provision.P{DB: pool, Admin: &broker{}, Mount: "agent_orchestrator"}
	if _, err := p.Create(ctx, provision.New{Slug: "tst", Prefix: "TST", Workflow: "software", Kind: "software"}, owner); err != nil {
		t.Fatal(err)
	}
	var active bool
	var why string
	pool.QueryRow(ctx, `SELECT p.active, coalesce((SELECT summary FROM ao.history WHERE project_id=p.id AND action='project.created'),'') FROM ao.projects p WHERE slug='tst'`).Scan(&active, &why)
	if active || !strings.Contains(why, "declares no evidence kind") {
		t.Fatalf("active=%v, history %q", active, why)
	}
}
