package memory_test

import (
	"agent_orchestrator/web/webtest"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
	memscreen "agent_orchestrator/web/screens/memory"
)

// fakeMem is the broker's memory call with two staged notes and one verified. Like hms, verify and retire take `id` and refuse any other argument, and list_memory names the project.
type fakeMem struct {
	mu    sync.Mutex
	notes []memory.Note
	calls []string
}

var hmsArgs = map[string]map[string]bool{"list_memory": {"project": true, "status": true, "limit": true, "offset": true}, "verify": {"id": true, "project": true}, "retire": {"id": true, "reason": true, "project": true}}

func (f *fakeMem) MemoryCall(_ context.Context, ns string, kind memory.Kind, tool string, args map[string]any) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, ns+" "+string(kind)+" "+tool+" "+fmt.Sprint(args["project"]))
	for k := range args {
		if !hmsArgs[tool][k] {
			return "", fmt.Errorf("hms %s: validating \"arguments\": unexpected additional property %q", tool, k)
		}
	}
	switch tool {
	case "list_memory":
		var out []memory.Note
		for _, n := range f.notes {
			if args["status"] == "" || args["status"] == n.Status {
				out = append(out, n)
			}
		}
		b, _ := json.Marshal(memory.Listing{Project: ns, Total: len(out), Notes: out})
		return string(b), nil
	case "verify", "retire":
		for i := range f.notes {
			if f.notes[i].Short == args["id"] {
				if tool == "retire" { // hms deletes a retired note (git keeps its text)
					f.notes = append(f.notes[:i], f.notes[i+1:]...)
				} else {
					f.notes[i].Status = "active"
				}
				return "ok", nil
			}
		}
		return "", fmt.Errorf("hms %s: no note %v", tool, args["id"])
	}
	return "", nil
}

// memEnv is a database with the seed and two users (boss the owner, guest a member), the memory screen over fm, and a client per login.
func memEnv(t *testing.T, fm *fakeMem) (pool *pgxpool.Pool, login func(string) *http.Client, do func(*http.Client, string, string, url.Values) (int, string)) {
	t.Helper()
	ctx := context.Background()
	var err error
	pool, err = store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	for login, role := range map[string]string{"boss": "owner", "guest": "member"} {
		hash, _ := core.HashPassword("a long enough password")
		var id int64
		pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user',$1) RETURNING id`, login).Scan(&id)
		pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,$2,$2,$3,$4)`, id, login, role, hash)
	}
	pool.Exec(ctx, `INSERT INTO ao.secret_refs(name,bao_path,bao_field) VALUES ('memory/ao-p-demo/admin','agent_orchestrator/memory/ao-p-demo','admin')`)
	srv := core.New(pool, 1)
	memscreen.Register(memscreen.Deps{Core: srv, DB: pool, Mem: fm})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	login = func(who string) *http.Client {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {who}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
			t.Fatalf("login %s", who)
		}
		return c
	}
	do = func(c *http.Client, method, path string, v url.Values) (int, string) {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", ts.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	return
}

// The owner sees what agents learned without a transcript (D4): staged notes with their author, and the project's active notes too; Verify and Retire send hms's `id` and leave a history row.
func TestStagedNotesAreListedWithTheirWriterAndVerifyAndRetireLeaveAHistoryRow(t *testing.T) {
	ctx := context.Background()
	fm := &fakeMem{notes: []memory.Note{
		{Short: "aaaa1111", Status: "unverified", Author: "engineer", Text: "page/x: the footer is cached", Created: "2026-11-09"},
		{Short: "bbbb2222", Status: "unverified", Author: "reviewer", Text: "plugin/y: is off on purpose"},
		{Short: "cccc3333", Status: "active", Author: "owner", Text: "a seeded fact"},
		{Short: "dddd4444", Status: "active", Author: "engineer", Text: "theme/z: verified earlier"}}}
	pool, login, do := memEnv(t, fm)
	boss := login("boss")
	// a project without memory (none connected, or not made yet) is a page that says so and where to go, not a 404 behind the project's Memory tab; a project that is not there is
	if code, body := do(boss, "GET", "/projects/second/memory", nil); code != 200 || !strings.Contains(body, "has no memory") || !strings.Contains(body, `href="/memory"`) {
		t.Errorf("a project without memory: %d %q", code, body)
	}
	if code, _ := do(boss, "GET", "/projects/nope/memory", nil); code != 404 {
		t.Errorf("a project that is not there: %d", code)
	}
	_, body := do(boss, "GET", "/projects/demo/memory", nil)
	for _, want := range []string{"Staged (2)", "written by engineer", "written by reviewer", "the footer is cached", `data-note="aaaa1111"`, "Active (2)", "a seeded fact", "theme/z: verified earlier", `data-active="dddd4444"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if staged := body[strings.Index(body, `id="staged"`):strings.Index(body, `id="active"`)]; strings.Contains(staged, "a seeded fact") {
		t.Errorf("an active note is listed as staged")
	}
	if code, _ := do(boss, "POST", "/projects/demo/memory/verify", url.Values{"id": {"aaaa1111"}}); code != 303 {
		t.Fatalf("verify: %d", code)
	}
	if code, _ := do(boss, "POST", "/projects/demo/memory/retire", url.Values{"id": {"bbbb2222"}}); code != 303 {
		t.Fatalf("retire: %d", code)
	}
	_, body = do(boss, "GET", "/projects/demo/memory", nil)
	if !strings.Contains(body, "Staged (0)") || !strings.Contains(body, "Active (3)") || strings.Contains(body, "plugin/y") {
		t.Errorf("after verify and retire:\n%s", body)
	}
	// an active note the owner finds wrong can be retired from the same page
	if code, _ := do(boss, "POST", "/projects/demo/memory/retire", url.Values{"id": {"dddd4444"}}); code != 303 {
		t.Errorf("retire an active note: %d", code)
	}
	var n int
	for _, a := range []string{"memory.verified", "memory.retired"} {
		pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action=$1 AND summary LIKE '%written by%'`, a).Scan(&n)
		if want := map[string]int{"memory.verified": 1, "memory.retired": 2}[a]; n != want {
			t.Errorf("history rows %s: %d, want %d", a, n, want)
		}
	}
	for _, c := range fm.calls {
		if !strings.HasPrefix(c, "ao-p-demo admin ") || !strings.HasSuffix(c, " ao-p-demo") {
			t.Errorf("a call went to %q: only the project's own namespace, as admin, with project = the namespace", c)
		}
	}
	if code, _ := do(boss, "POST", "/projects/demo/memory/verify", url.Values{"id": {"aaaa1111"}}); code != 409 {
		t.Errorf("verifying a note that is no longer staged must say so: %d", code)
	}
	if code, _ := do(login("guest"), "POST", "/projects/demo/memory/verify", url.Values{"id": {"aaaa1111"}}); code != 403 {
		t.Errorf("a member verified a note: %d", code)
	}
}

// The page says who verified each note; the owner's verify is recorded, a merged note of the owner's can be stopped, and a record that cannot be written changes nothing.
func TestThePageSaysWhoVerifiedAndTheOwnerCanStopAMergedNote(t *testing.T) {
	ctx := context.Background()
	fm := &fakeMem{notes: []memory.Note{
		{ID: "notes/ao-p-demo/n-new.md", Short: "aaaa1111", Status: "unverified", Text: "page/x: new"},
		{ID: "notes/ao-p-demo/n-again.md", Short: "bbbb2222", Status: "unverified", Text: "page/x: decided before"},
		{ID: "notes/ao-p-demo/n-old.md", Short: "cccc3333", Status: "active", Text: "verified before curation"}}}
	pool, login, do := memEnv(t, fm)
	boss := login("boss")
	var project int64
	if err := pool.QueryRow(ctx, `SELECT id FROM ao.projects WHERE slug='demo'`).Scan(&project); err != nil {
		t.Fatal(err)
	}
	page := func() string { _, body := do(boss, "GET", "/projects/demo/memory", nil); return body }
	if body := page(); !strings.Contains(body, "verified by the owner") {
		t.Errorf("a note verified before curation is not the owner's:\n%s", body)
	}
	fm.notes = append(fm.notes, memory.Note{ID: "notes/ao-p-demo/n-dep.md", Short: "dddd4444", Status: "active", Text: "the deputy's"},
		memory.Note{ID: "notes/ao-p-demo/n-none.md", Short: "eeee5555", Status: "active", Text: "nobody's"})
	for _, q := range []string{
		`INSERT INTO ao.memory_record(project_id, note, state, who, body) VALUES ($1,'n-dep.md','verified','deputy-owner','the deputy''s')`,
		`INSERT INTO ao.memory_record(project_id, note, state, who, body) VALUES ($1,'n-again.md','retired','owner','page/x: decided before')`,
		`INSERT INTO ao.memory_record(project_id, note, state, who, body) VALUES ($1,'n-wiki.md','merged','owner','a merged word of the owner')`,
		`INSERT INTO ao.memory_record(project_id, note, state, who, body) VALUES ($1,'n-wikidep.md','merged','deputy-owner','a merged word of the deputy')`,
	} {
		if _, err := pool.Exec(ctx, q, project); err != nil {
			t.Fatal(err)
		}
	}
	body := page()
	for _, want := range []string{"verified by the deputy-owner", "no record of who verified it", "The owner decided the same text before", "In the wiki, verified by the owner (1)", "a merged word of the owner", `value="n-wiki.md"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(body, "a merged word of the deputy") {
		t.Error("the deputy-owner's merged note is listed as the owner's")
	}
	if code, _ := do(boss, "POST", "/projects/demo/memory/verify", url.Values{"id": {"aaaa1111"}}); code != 303 {
		t.Fatalf("verify: %d", code)
	}
	var who string
	if err := pool.QueryRow(ctx, `SELECT who||' '||state FROM ao.memory_record WHERE note='n-new.md'`).Scan(&who); err != nil || who != "owner verified" {
		t.Errorf("the owner's verify: %q %v", who, err)
	}
	if code, _ := do(boss, "POST", "/projects/demo/memory/stop", url.Values{"id": {"n-wiki.md"}}); code != 303 {
		t.Fatalf("stop: %d", code)
	}
	if code, _ := do(boss, "POST", "/projects/demo/memory/stop", url.Values{"id": {"n-wiki.md"}}); code != 409 {
		t.Errorf("stopping twice: %d", code)
	}
	if strings.Contains(page(), "a merged word of the owner") {
		t.Error("a stopped note is still listed")
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE ao.memory_record RENAME TO memory_record_away`); err != nil {
		t.Fatal(err)
	}
	calls := len(fm.calls)
	if code, body := do(boss, "POST", "/projects/demo/memory/retire", url.Values{"id": {"cccc3333"}}); code != 500 || !strings.Contains(body, "Nothing was changed") {
		t.Errorf("retire with no record: %d %q", code, body)
	}
	for _, c := range fm.calls[calls:] {
		if strings.Contains(c, " retire ") {
			t.Error("the service was told to retire a note whose decision was not recorded")
		}
	}
	if !strings.Contains(page(), "Who verified each note cannot be read") {
		t.Error("the page does not say the record cannot be read")
	}
}
