package projects_test

import (
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/web/webtest"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/seed"
	envsvc "agent_orchestrator/pkg/service/environment"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/pkg/wfbind"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/projects"
)

// flaky is a broker that fails a chosen step until told to stop: memory (MemoryEnsure) or the vault (SecretExists/WriteSecret). It records what it was asked.
type flaky struct {
	mu                    sync.Mutex
	failMemory, failVault bool
	failWrite             bool
	versions              map[string]int
	ensured               []string
	written, existing     map[string]string
}

func (f *flaky) MemoryEnsure(_ context.Context, ns, scope string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failMemory {
		return errors.New("the memory service did not answer")
	}
	f.ensured = append(f.ensured, ns+"/"+scope)
	return nil
}
func (f *flaky) SecretExists(_ context.Context, bao string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failVault {
		return false, errors.New("the vault is sealed")
	}
	_, ok := f.written[bao]
	return ok, nil
}
func (f *flaky) WriteSecret(_ context.Context, name, v string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.written[name] = v
	return nil
}

func newSite(t *testing.T, b *flaky) (*pgxpool.Pool, *httptest.Server) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	// these pages are tested on an install with a memory service connected (its server rows, as `ao memory seed` makes them): the memory step is one of a project's steps
	seeded := &provision.P{DB: pool, Admin: &flaky{written: map[string]string{}}, Mount: "agent_orchestrator"}
	if err := seeded.Servers(ctx, "http://127.0.0.1:1/mcp"); err != nil {
		t.Fatal(err)
	}
	if err := seeded.Complete(ctx); err != nil { // the agents' notebooks and tokens, as that seed makes them
		t.Fatal(err)
	}
	for login, role := range map[string]string{"boss": "owner", "guest": "member"} {
		hash, _ := core.HashPassword("a long enough password")
		var id int64
		pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user',$1) RETURNING id`, login).Scan(&id)
		pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,$2,$2,$3,$4)`, id, login, role, hash)
	}
	srv := core.New(pool, 1)
	deps := projects.Deps{Core: srv, DB: pool}
	if b != nil {
		deps = projects.LiveDeps(srv, pool, b, "agent_orchestrator", nil) // what cmd/ao serve builds
	}
	deps.Targets = &svc.Targets{UoW: store.UnitOfWork{DB: pool}, Servers: &svc.ToolServers{UoW: store.UnitOfWork{DB: pool}, Checker: &siteCheck{}, Never: noNever{}}}
	deps.Env = &envsvc.Service{UoW: store.UnitOfWork{DB: pool}}                                    // the plan page's own judge; no skill sources here, so a skill is not judged
	deps.Env.Deputy = func(c context.Context) (string, error) { return wfbind.DeputyGap(c, pool) } // as cmd/ao serve wires it
	projects.Register(deps)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return pool, ts
}

func login(t *testing.T, ts *httptest.Server, who string) *http.Client {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {who}, "password": {"a long enough password"}})
	if err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v %v", resp, err)
	}
	return c
}

func send(t *testing.T, c *http.Client, ts *httptest.Server, method, path string, v url.Values) (int, string, string) {
	req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", ts.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header.Get("Location")
}

var form = url.Values{"slug": {"guinea"}, "prefix": {"GNP"}, "workflow": {"software"}, "kind": {"software"}}

// The dialog makes the project and its memory and vault folder in one step, with no manual step; the page says complete.
func TestTheDialogMakesAProjectCompleteByItself(t *testing.T) {
	b := &flaky{written: map[string]string{}}
	pool, ts := newSite(t, b)
	c := login(t, ts, "boss")
	if code, body, _ := send(t, c, ts, "GET", "/projects/new", nil); code != 200 || !strings.Contains(body, `id="new-project-form"`) {
		t.Fatalf("the dialog: %d", code)
	}
	code, _, loc := send(t, c, ts, "POST", "/projects/new", form)
	if code != 303 || loc != "/projects/guinea" {
		t.Fatalf("create: %d %q", code, loc)
	}
	if len(b.ensured) != 1 || b.ensured[0] != "ao-p-guinea/project" {
		t.Errorf("the broker was asked for %v", b.ensured)
	}
	var n int
	pool.QueryRow(context.Background(), `SELECT count(*) FROM ao.secret_refs WHERE name='memory/ao-p-guinea/admin'`).Scan(&n)
	if n != 1 {
		t.Errorf("memory admin token rows: %d", n)
	}
	if _, ok := b.written["projects/guinea/expected-keys"]; !ok {
		t.Errorf("the project's place in the vault was not prepared: %v", b.written)
	}
	if _, body, _ := send(t, c, ts, "GET", "/projects/guinea", nil); !strings.Contains(body, `id="creation-state">complete`) {
		t.Errorf("the page does not say complete")
	}
	if pool.QueryRow(context.Background(), `SELECT 1 FROM ao.history WHERE action='project.created' AND summary LIKE '%guinea%'`).Scan(&n) != nil || pool.QueryRow(context.Background(), `SELECT 1 FROM ao.history WHERE action='project.provision' AND summary LIKE '%memory ok%'`).Scan(&n) != nil {
		t.Errorf("the journal lacks the creation or the steps")
	}
}

// A creation that fails shows the step and its words on the project page; Retry finishes it; a re-run of a complete project changes nothing; readiness refuses the incomplete one.
func TestAFailedStepIsShownAndRetryFinishesIt(t *testing.T) {
	b := &flaky{written: map[string]string{}, failMemory: true}
	pool, ts := newSite(t, b)
	c := login(t, ts, "boss")
	if code, _, loc := send(t, c, ts, "POST", "/projects/new", form); code != 303 || loc != "/projects/guinea" {
		t.Fatalf("create: %d %q", code, loc)
	}
	_, body, _ := send(t, c, ts, "GET", "/projects/guinea", nil)
	for _, want := range []string{`id="creation-state"`, "incomplete", `data-step="memory" data-status="failed"`, "the memory service did not answer", `id="retry-creation"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	b.failMemory = false
	if code, _, loc := send(t, c, ts, "POST", "/projects/guinea/retry", nil); code != 303 || !strings.Contains(loc, "retried=done") {
		t.Fatalf("retry: %d %q", code, loc)
	}
	if _, body, _ = send(t, c, ts, "GET", "/projects/guinea", nil); !strings.Contains(body, `id="creation-state">complete`) || strings.Contains(body, `id="retry-creation"`) {
		t.Errorf("after the retry the project is not complete")
	}
	before := len(b.written)
	var tokens0, bindings int
	pool.QueryRow(context.Background(), `SELECT count(*) FROM ao.secret_refs WHERE name LIKE 'memory/ao-p-guinea/%'`).Scan(&tokens0)
	send(t, c, ts, "POST", "/projects/guinea/retry", nil)
	pool.QueryRow(context.Background(), `SELECT count(*) FROM ao.secret_refs WHERE name LIKE 'memory/ao-p-guinea/%'`).Scan(&bindings)
	if tokens0 < 2 || bindings != tokens0 || len(b.written) != before {
		t.Errorf("a repeat changed something: %d token rows, %d -> %d vault writes", bindings, before, len(b.written))
	}
}

// Interrupted creation: the vault step failed after the memory step worked; a re-run ends complete, and the memory is not made twice.
func TestAnInterruptedCreationIsFinishedByARerun(t *testing.T) {
	b := &flaky{written: map[string]string{}, failVault: true}
	_, ts := newSite(t, b)
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", form)
	_, body, _ := send(t, c, ts, "GET", "/projects/guinea", nil)
	if !strings.Contains(body, `data-step="memory" data-status="ok"`) || !strings.Contains(body, `data-step="vault" data-status="failed"`) || !strings.Contains(body, "the vault is sealed") {
		t.Fatalf("the page does not show memory ok and the vault step failed:\n%s", body)
	}
	b.failVault = false
	send(t, c, ts, "POST", "/projects/guinea/retry", nil)
	if _, body, _ = send(t, c, ts, "GET", "/projects/guinea", nil); !strings.Contains(body, `id="creation-state">complete`) {
		t.Errorf("not complete after the re-run")
	}
}

// Words for a name that cannot be used, nothing written; only the owner creates; an instance without a broker makes no project without a memory.
func TestTheDialogRefusesInWordsAndOnlyTheOwnerCreates(t *testing.T) {
	b := &flaky{written: map[string]string{}}
	pool, ts := newSite(t, b)
	c := login(t, ts, "boss")
	for name, v := range map[string]url.Values{
		"slug":     {"slug": {"Not A Slug"}, "prefix": {"GNP"}, "workflow": {"software"}, "kind": {"software"}},
		"prefix":   {"slug": {"x"}, "prefix": {"g"}, "workflow": {"software"}, "kind": {"software"}},
		"workflow": {"slug": {"x"}, "prefix": {"GNP"}, "workflow": {"nope"}, "kind": {"software"}},
	} {
		code, body, _ := send(t, c, ts, "POST", "/projects/new", v)
		if code != 422 || !strings.Contains(body, `id="refusal"`) {
			t.Errorf("%s: %d, no refusal in words", name, code)
		}
	}
	var n int
	pool.QueryRow(context.Background(), `SELECT count(*) FROM ao.projects WHERE slug IN ('x','not a slug')`).Scan(&n)
	if n != 0 || len(b.ensured) != 0 {
		t.Errorf("a refused dialog wrote something: %d projects, %v", n, b.ensured)
	}
	if code, _, _ := send(t, login(t, ts, "guest"), ts, "POST", "/projects/new", form); code != 403 {
		t.Errorf("a member created a project: %d", code)
	}
	_, ts2 := newSite(t, nil)
	if code, body, _ := send(t, login(t, ts2, "boss"), ts2, "POST", "/projects/new", form); code != 503 || !strings.Contains(body, "no broker") {
		t.Errorf("without a broker: %d", code)
	}
}

// Binding (design 4.2): a project made for a workflow it cannot run yet (no server slot, no connector) is made STOPPED, and its page says in words what is missing; one that can run
// its workflow is made running and says "ok". The owner learns it here, not when a card stalls.
func TestAProjectThatCannotRunItsWorkflowIsMadeStoppedAndSaysWhy(t *testing.T) {
	b := &flaky{written: map[string]string{}}
	pool, ts := newSite(t, b)
	c := login(t, ts, "boss")
	active := func(slug string) (a bool) {
		pool.QueryRow(context.Background(), `SELECT active FROM ao.projects WHERE slug=$1`, slug).Scan(&a)
		return
	}
	if code, _, _ := send(t, c, ts, "POST", "/projects/new", form); code != 303 { // the "software" workflow takes server slots and restore points
		t.Fatalf("create: %d", code)
	}
	if active("guinea") {
		t.Errorf("a project that cannot run its workflow was made running")
	}
	_, page, _ := send(t, c, ts, "GET", "/projects/guinea", nil)
	for _, want := range []string{`id="missing-summary"`, "tool server", "code host or connector"} { // the plain summary (journey 3.2), not one line per node
		if !strings.Contains(page, want) {
			t.Errorf("the page does not say %q:\n%s", want, page)
		}
	}
	ok := url.Values{"slug": {"fine"}, "prefix": {"FIN"}, "workflow": {"skeleton"}, "kind": {"software"}}
	if code, _, _ := send(t, c, ts, "POST", "/projects/new", ok); code != 303 {
		t.Fatalf("create: %d", code)
	}
	var why string
	pool.QueryRow(context.Background(), `SELECT summary FROM ao.history WHERE action='project.created' AND project_id=(SELECT id FROM ao.projects WHERE slug='fine')`).Scan(&why)
	if active("fine") || !strings.Contains(why, "declares no evidence kind") { // its workflow has a tester and a new project declares no evidence: stopped, as the turn-on refuses it too
		t.Errorf("a project with a tester and no evidence kind was made running, or the history does not say why: active=%v %q", active("fine"), why)
	}
	declared(t, pool, "fine")
	if _, page, _ := send(t, c, ts, "GET", "/projects/fine", nil); !strings.Contains(page, `id="ready-summary"`) {
		t.Errorf("the page does not say ok:\n%s", page)
	}
}

// The Projects list shows every project to the owner and to a member, with active/stopped, the binding words and the open cards, links to the project page and board; only the owner sees New project.
func TestTheProjectsListShowsEachProject(t *testing.T) {
	pool, ts := newSite(t, nil)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE ao.projects SET active=false WHERE slug='demo'`); err != nil {
		t.Fatal(err)
	}
	var open int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.slug='demo' AND c.state<>'done'`).Scan(&open)
	var system string // the system project (AO itself) is no project people work in: the list leaves it out, as the board does (store.ListedProjectSQL)
	if err := pool.QueryRow(ctx, `SELECT slug FROM ao.projects WHERE kind='system'`).Scan(&system); err != nil {
		t.Fatalf("the seed made no system project: %v", err)
	}
	for _, who := range []string{"boss", "guest"} {
		c := login(t, ts, who)
		code, body, _ := send(t, c, ts, "GET", "/projects", nil)
		if code != 200 || !strings.Contains(body, `data-project="demo"`) || !strings.Contains(body, `href="/projects/demo"`) || !strings.Contains(body, `href="/board/demo"`) {
			t.Fatalf("%s: list %d:\n%s", who, code, body)
		}
		if strings.Contains(body, `data-project="`+system+`"`) {
			t.Errorf("%s: the system project %q is listed", who, system)
		}
		if !strings.Contains(body, `data-state="stopped"`) || !strings.Contains(body, "data-binding>") {
			t.Errorf("%s: no stopped tag or binding words", who)
		}
		if !strings.Contains(body, strconv.Itoa(open)+" open card") {
			t.Errorf("%s: open cards %d not shown", who, open)
		}
		if has := strings.Contains(body, `href="/projects/new"`); has != (who == "boss") {
			t.Errorf("%s: New project button present=%v", who, has)
		}
		if code, _, _ := send(t, c, ts, "GET", "/projects/new", nil); code != 200 {
			t.Errorf("%s: /projects/new %d", who, code)
		}
	}
}

// A project whose workflow names an agent without a memory token says so on its page, with a button that makes it.
func TestTheProjectPageMakesAMissingMemoryToken(t *testing.T) {
	b := &flaky{written: map[string]string{}}
	pool, ts := newSite(t, b)
	c := login(t, ts, "boss")
	send(t, c, ts, "POST", "/projects/new", form)
	if _, err := pool.Exec(context.Background(), `DELETE FROM ao.secret_refs WHERE name='memory/ao-p-guinea/run.engineer'`); err != nil {
		t.Fatal(err)
	}
	b.failMemory = true
	_, body, _ := send(t, c, ts, "GET", "/projects/guinea", nil)
	for _, want := range []string{"a memory token is missing", "A memory token is missing for engineer", `id="make-memory-tokens"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if _, _, loc := send(t, c, ts, "POST", "/projects/guinea/retry", nil); !strings.Contains(loc, "retried=failed") {
		t.Errorf("with the memory service down: %q", loc)
	}
	var notOK int // a failed press must not stop a project that works
	pool.QueryRow(context.Background(), `SELECT count(*) FROM ao.project_provision v JOIN ao.projects p ON p.id=v.project_id WHERE p.slug='guinea' AND v.status<>'ok'`).Scan(&notOK)
	_, body, _ = send(t, c, ts, "GET", "/projects/guinea?retried=failed", nil)
	if notOK != 0 || strings.Contains(body, "incomplete") || strings.Contains(body, "A step still fails") || !strings.Contains(body, "Not every memory token could be made") {
		t.Errorf("after the failed press: %d steps not ok, or the page says a step failed", notOK)
	}
	b.failMemory = false
	if _, _, loc := send(t, c, ts, "POST", "/projects/guinea/retry", nil); !strings.Contains(loc, "retried=done") {
		t.Errorf("the button: %q", loc)
	}
	if _, body, _ = send(t, c, ts, "GET", "/projects/guinea", nil); !strings.Contains(body, `id="creation-state">complete`) || strings.Contains(body, `id="make-memory-tokens"`) {
		t.Error("the page still says a token is missing")
	}
}
