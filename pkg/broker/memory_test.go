package broker

import (
	"agent_orchestrator/pkg/ready"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/store/dbtest"
)

// A stand-in hms: the SDK's server with hms's tool names. learn and recall are typed like hms's own (internal/server/server.go LearnIn, RecallIn), so the SDK refuses an argument they
// do not name exactly as hms does ("validating \"arguments\""); the rest answer with what they were called with. Every request body and credential is kept, so the test sees exactly what the
// gateway sent. (The real hms is proved in pkg/memory's integration test; this test is about the gateway.)
type memBackend struct {
	srv    *httptest.Server
	mu     sync.Mutex
	calls  []map[string]any
	auth   []string
	bodies []string
	// recallAnswer is what recall answers; empty: "ok". failRecall makes recall an error (the back end is struggling).
	recallAnswer string
	failRecall   bool
}

type hmsLearnIn struct {
	Text       string `json:"text"`
	Project    string `json:"project,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Supersedes string `json:"supersedes,omitempty"`
}

type hmsRecallIn struct {
	Query   string `json:"query"`
	Project string `json:"project,omitempty"`
	Layer   string `json:"layer,omitempty"`
	Budget  int    `json:"budget,omitempty"`
}

func newMemBackend(t *testing.T) *memBackend {
	m := &memBackend{}
	s := mcp.NewServer(&mcp.Implementation{Name: "hms", Version: "1"}, nil)
	keep := func(name string, v any) {
		var a map[string]any
		b, _ := json.Marshal(v)
		json.Unmarshal(b, &a)
		if a == nil {
			a = map[string]any{}
		}
		a["_tool"] = name
		m.mu.Lock()
		m.calls = append(m.calls, a)
		m.mu.Unlock()
	}
	ok := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}
	mcp.AddTool(s, &mcp.Tool{Name: "learn", Description: "learn"}, func(_ context.Context, _ *mcp.CallToolRequest, in hmsLearnIn) (*mcp.CallToolResult, any, error) {
		keep("learn", in)
		return ok, nil, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "recall", Description: "recall"}, func(_ context.Context, _ *mcp.CallToolRequest, in hmsRecallIn) (*mcp.CallToolResult, any, error) {
		keep("recall", in)
		m.mu.Lock()
		ans, fail := m.recallAnswer, m.failRecall
		m.mu.Unlock()
		if fail {
			return nil, nil, fmt.Errorf("the index is being rebuilt")
		}
		if ans != "" {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: ans}}}, nil, nil
		}
		return ok, nil, nil
	})
	obj := json.RawMessage(`{"type":"object"}`)
	for _, name := range []string{"retire", "verify", "list_memory", "stats", "fact_add"} {
		name := name
		s.AddTool(&mcp.Tool{Name: name, Description: name, InputSchema: obj}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var a map[string]any
			json.Unmarshal(r.Params.Arguments, &a)
			keep(name, a)
			return ok, nil
		})
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true})
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		m.mu.Lock()
		m.auth = append(m.auth, r.Header.Get("Authorization"))
		m.bodies = append(m.bodies, string(b))
		m.mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

// sent says whether any request the back end received carried s.
func (m *memBackend) sent(s string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.bodies {
		if strings.Contains(b, s) {
			return true
		}
	}
	return false
}

func (m *memBackend) last() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.calls) == 0 {
		return nil
	}
	return m.calls[len(m.calls)-1]
}

type noEnsure struct{}

func (noEnsure) MemoryEnsure(context.Context, string, string) error { return nil }
func (noEnsure) SecretExists(context.Context, string) (bool, error) { return true, nil }
func (noEnsure) WriteSecret(context.Context, string, string) error  { return nil }

// T-ISOLATION at the gateway (backlog M4.1, M4.6, D16): a run of project demo is given its own project's memory, its agent's notebook and the shared space, as three ordinary servers whose
// credential is templated, each with the token of ITS namespace and only the tools of the row's list; the gateway sends the agent's arguments as they are (hms resolves the project from the
// token: the real hms is proved in pkg/memory's and the isolation test), and project B's memory has no token in this run at all.
func TestAMemoryMountPresentsOnlyTheRunsOwnTokensAndTools(t *testing.T) {
	for _, mode := range []string{"ro", "rw"} { // rw would show every tool the back end has, were it not for the mount's own list
		t.Run(mode, func(t *testing.T) { memoryMount(t, mode) })
	}
}

// memoryWorld is a world with every memory namespace provisioned against a stand-in hms, not yet serving.
func memoryWorld(t *testing.T, mode string) (*world, *memBackend) {
	w := newWorld(t, opts{mode: mode})
	mb := newMemBackend(t)
	ctx := context.Background()
	p := &provision.P{DB: w.pool, Admin: noEnsure{}, Mount: "agent_orchestrator"}
	if err := p.Servers(ctx, mb.srv.URL); err != nil {
		t.Fatal(err)
	}
	dbtest.Project(t, ctx, w.pool, "skeleton", `INSERT INTO ao.projects(slug,prefix,kind,workflow_id) SELECT 'bproj','BPR','software',id FROM ao.workflows WHERE slug='skeleton' RETURNING id`)
	for _, ns := range []struct{ scope, ns, name string }{{"project", "ao-p-demo", "demo"}, {"project", "ao-p-bproj", "bproj"}, {"agent", "ao-a-engineer", "engineer"}, {"agent", "ao-a-reviewer", "reviewer"}, {"shared", "ao-shared", "factory"}} {
		if err := p.Namespace(ctx, ns.scope, ns.ns, ns.name); err != nil {
			t.Fatal(err)
		}
		f := map[string]any{"agent": "agent-token-" + ns.ns, "read": "read-token-" + ns.ns, "admin": "admin-token-" + ns.ns}
		for _, a := range agentNames(t, w.pool) { // every agent in ao.agents, not a written list
			f[memory.RunField(a)] = "run-token-" + a + "-" + ns.ns
		}
		w.bao.set("agent_orchestrator", "memory/"+ns.ns, f)
	}
	return w, mb
}

func memoryMount(t *testing.T, mode string) {
	w, mb := memoryWorld(t, mode)
	envWithLogin(t, w) // a secret the run holds (a tool credential file); the model key stays with the broker
	w.serve()
	names := func(cs *mcp.ClientSession) string {
		n := toolNames(t, cs)
		sort.Strings(n)
		return strings.Join(n, ",")
	}

	proj := w.session("project_memory")
	if got := names(proj); got != "learn,recall" {
		t.Fatalf("project_memory shows %q: a run is shown recall and learn only", got)
	}
	// D16: the gateway does not rewrite `project`: the back end gets what the agent sent (and no project when none was sent), always under demo's token (checked below)
	for _, asked := range []string{"bproj", "ao-p-bproj", "*", "demo", ""} {
		if _, err := callTool(t, proj, "recall", map[string]any{"query": "secrets of b", "project": asked}); err != nil {
			t.Fatal(err)
		}
		if got := mb.last(); got["project"] != asked && !(asked == "" && got["project"] == nil) || got["_tool"] != "recall" {
			t.Errorf("asked for project %q: the back end was called with %v", asked, got)
		}
	}
	// M7.0: the author is the token's grant name (hms), so the gateway adds nothing to a note: a learn reaches hms with what the agent sent, and hms (which
	// refuses an argument it does not know) takes it. supersedes passes: hms itself refuses a staged token's supersede of a verified note (store/write.go:127).
	res, err := callTool(t, proj, "learn", map[string]any{"text": "page/x: a fact", "project": "bproj", "kind": "gotcha", "supersedes": "428e21d7"})
	if err != nil || res.IsError {
		t.Fatalf("learn: %v %v", textOf(res), err)
	}
	if got := mb.last(); got["project"] != "bproj" || got["kind"] != "gotcha" || got["supersedes"] != "428e21d7" || got["_tool"] != "learn" {
		t.Errorf("a note must reach the back end with the agent's own arguments, it saw %v", got)
	}
	if mb.sent(`"origin"`) {
		t.Errorf("the gateway sent an origin: hms takes the author from the token")
	}
	// an argument hms does not know is the agent's mistake: it reaches the agent as hms's refusal, not silently removed
	before := len(mb.calls)
	res, err = callTool(t, proj, "learn", map[string]any{"text": "page/y: a claim", "status": "active"})
	if err != nil || !res.IsError || !strings.Contains(textOf(res), "status") || len(mb.calls) != before || !mb.sent(`"status":"active"`) {
		t.Errorf("a learn with status must reach hms and come back as its refusal: %v %q, %d stored", err, textOf(res), len(mb.calls)-before)
	}
	// D4: a learn that carries one of the run's own secret values (a tool credential of its env, held as a file) is refused before it leaves; the back end never sees the value
	key := toolUser
	res, err = callTool(t, proj, "learn", map[string]any{"text": "provider: the key is " + key})
	if err != nil || !res.IsError || strings.Contains(textOf(res), key) {
		t.Errorf("a learn with the run's key must be refused in words that do not repeat it: %v %q", err, textOf(res))
	}
	if mb.sent(key) {
		t.Errorf("the run's key reached the memory service")
	}
	if raw := w.q(`(SELECT string_agg(coalesce(args_redacted::text,''),' ') FROM ao.tool_calls WHERE run_id=$1)`, w.runID); strings.Contains(raw, key) {
		t.Errorf("the key is in tool_calls: %s", raw)
	}
	if _, err := callTool(t, w.session("agent_memory"), "learn", map[string]any{"text": "mine: a note", "supersedes": "ab12cd34"}); err != nil {
		t.Fatal(err)
	}
	if got := mb.last(); got["supersedes"] != "ab12cd34" || got["project"] != nil {
		t.Errorf("the agent's own notebook keeps supersedes and sends no project of its own, the back end saw %v", got)
	}
	// tools outside the table are not offered, and a raw call to one is refused before the back end
	for _, tool := range []string{"verify", "list_memory", "stats", "ingest_code", "retire"} {
		before := len(mb.calls)
		if code, out := w.raw("project_memory", `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"`+tool+`","arguments":{"project":"bproj"}}}`); strings.Contains(out, `"isError":false`) || len(mb.calls) != before {
			t.Errorf("%s reached the back end of project_memory: %d %s", tool, code, out)
		}
	}
	if got := names(w.session("agent_memory")); got != "learn,recall,retire" {
		t.Errorf("agent_memory shows %q", got)
	}
	if got := names(w.session("shared_memory")); got != "recall" {
		t.Errorf("shared_memory shows %q: the shared space is read only", got)
	}
	// each mount presented its own namespace's token, and no other: in the project, the token of this run's agent (D2: one staged token per agent per project, so hms names the author)
	want := map[string]bool{"Bearer run-token-engineer-ao-p-demo": true, "Bearer agent-token-ao-a-engineer": true, "Bearer read-token-ao-shared": true}
	mb.mu.Lock()
	for _, a := range mb.auth {
		if !want[a] {
			t.Errorf("the back end was called with %q", a)
		}
		if strings.Contains(a, "bproj") || strings.Contains(a, "admin-token") || strings.Contains(a, "reviewer") {
			t.Errorf("a token that is not this run's reached the back end: %q", a)
		}
	}
	mb.mu.Unlock()
	// the grant (what the broker keeps for the run) holds B's name nowhere
	// (a token VALUE of this world is "<kind>-token-<...>"; the mount notes the grant carries say "your token" in words, so the word alone is not what is looked for)
	raw := w.q(`(SELECT grant_json::text FROM ao.runs WHERE id=$1)`, w.runID)
	for _, bad := range []string{"bproj", "run-token-", "agent-token-", "read-token-", "admin-token-"} {
		if strings.Contains(raw, bad) {
			t.Errorf("the grant names another project or holds a token value (%q): %s", bad, raw)
		}
	}
	// the reviewer of the same project is given its own token, not the engineer's
	cred := func() string {
		g, err := BuildGrant(context.Background(), w.pool, w.key)
		if err != nil {
			t.Fatal(err)
		}
		if s := g.Server("project_memory"); s != nil && s.Cred != nil {
			return s.Cred.Path + "#" + s.Cred.Field
		}
		return ""
	}
	eng := cred()
	w.pool.Exec(context.Background(), `UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='reviewer'), agent_version_id=(SELECT current_version_id FROM ao.agents WHERE name='reviewer') WHERE id=$1`, w.runID)
	if rev := cred(); eng != "memory/ao-p-demo#"+memory.RunField("engineer") || rev != "memory/ao-p-demo#"+memory.RunField("reviewer") {
		t.Errorf("engineer and reviewer of one project must present their own tokens: %q, %q", eng, rev)
	}
}

// The refusal of a secret value on a server that keeps notes rests on reading the run's secrets. A secret that cannot be read (the vault errs, or is too slow) is a secret the call cannot be
// checked against: the call is refused, in words that say so, and the back end never sees it (fail closed; before, the unreadable value was dropped and the call went through).
func TestACallToAServerThatKeepsNotesIsRefusedWhenASecretCouldNotBeRead(t *testing.T) {
	w, mb := memoryWorld(t, "rw")
	envWithLogin(t, w) // a secret the run holds (a tool credential file); the model key stays with the broker
	w.serve()
	proj := w.session("project_memory")
	if res, err := callTool(t, proj, "learn", map[string]any{"text": "page/ok: a harmless fact"}); err != nil || res.IsError {
		t.Fatalf("with every secret readable a plain note must go through: %v %v", textOf(res), err)
	}
	before := len(mb.calls)
	w.bao.mu.Lock()
	delete(w.bao.data, "projects/demo/browser-admin") // a tool credential of the run can no longer be read
	w.bao.mu.Unlock()
	w.b.Vault.Forget("projects", "demo/browser-admin")
	res, err := callTool(t, proj, "learn", map[string]any{"text": "page/x: a fact with no secret in it"})
	if err != nil || !res.IsError || !strings.Contains(textOf(res), "could not be read") || !strings.Contains(textOf(res), "not made") {
		t.Errorf("a call to a server that keeps notes, with a secret of the run unreadable, must be refused in words that say a secret could not be read and the call was not made: %v %q", err, textOf(res))
	}
	if len(mb.calls) != before {
		t.Errorf("the call reached the back end although a secret could not be read (%d calls stored, was %d)", len(mb.calls), before)
	}
	if got := w.q(`(SELECT status FROM ao.tool_calls WHERE run_id=$1 ORDER BY id DESC LIMIT 1)`, w.runID); got != "refused" {
		t.Errorf("the call row ends %q, want refused", got)
	}
}

// Slice 5 review F3: a gateway call ends in a final status on EVERY exit path, and arguments that are not a JSON object (null included) are an error the model sees, not a panic. Since D16 the
// gateway no longer rewrites the arguments (so it no longer says "not a JSON object" itself): it passes them on as they came and the back end refuses them, its own schema check running before
// any tool code. This test pins that outcome exactly, per case: the model gets an error RESULT carrying the back end's words, the back end's tool never ran (no call stored), and the call row
// ends `error` (the back end answered with an error; never `sent`, never `unknown`, never `ok`), holding the arguments as they were sent. The same four cases against a real hms, where "stored"
// is a note in a listing, are TestAnArgumentThatIsNotAnObjectStoresNothingInARealHMS.
func TestACallWithArgumentsThatAreNotAnObjectEndsInAnErrorAndAFinalStatus(t *testing.T) {
	w, mb := memoryWorld(t, "rw")
	w.serve()
	for _, c := range []struct{ args, why string }{
		{`null`, `required: missing properties: [\"query\"]`}, // an absent object is an object with nothing in it: the missing `query` is what the back end names
		{`[1]`, `cannot unmarshal \"[1]\" into Go value of type map[string]interface {}`},
		{`"x"`, `cannot unmarshal \"\\\"x\\\"\" into Go value of type map[string]interface {}`},
		{`7`, `cannot unmarshal \"7\" into Go value of type map[string]interface {}`},
	} {
		before := len(mb.calls)
		code, out := w.raw("project_memory", `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"recall","arguments":`+c.args+`}}`)
		if code != 200 || !strings.Contains(out, `"isError":true`) || !strings.Contains(out, `validating \"arguments\"`) || !strings.Contains(out, c.why) || strings.Contains(out, `"isError":false`) {
			t.Errorf("arguments %s: want HTTP 200 with an error result `validating \"arguments\": ...%s`, got %d %s", c.args, c.why, code, out)
		}
		if len(mb.calls) != before {
			t.Errorf("arguments %s: the back end's tool ran (%d calls stored, was %d)", c.args, len(mb.calls), before)
		}
	}
	// the rows: exactly the four, all `error` with is_error, holding the arguments as sent, in the order sent; no row is left `sent` and none is `unknown` (the back end DID answer) or `refused` (the gateway did not refuse)
	if got := w.q(`(SELECT string_agg(status||':'||is_error::text||':'||args_redacted::text, ' ' ORDER BY id) FROM ao.tool_calls WHERE run_id=$1 AND tool='recall')`, w.runID); got != `error:true:null error:true:[1] error:true:"x" error:true:7` {
		t.Errorf("the call rows (status:is_error:arguments) are %q", got)
	}
	if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND tool='recall' AND status NOT IN ('error'))`, w.runID); n != "0" {
		t.Errorf("%s recall rows of the run are not in the final status `error`", n)
	}
	if len(mb.calls) != 0 {
		t.Errorf("the back end stored %d calls: %v", len(mb.calls), mb.calls)
	}
}

// D2 at the broker: a project's tokens are the owner's and one staged token per agent the project's bindings name (secret_refs memory/<ns>/run.<agent>, written by provisioning), each with
// the agent as its grant name, so hms writes that name as the author. The value goes to the vault, the token file gets the digest only.
func TestAProjectGetsOneStagedTokenPerAgentNamedForIt(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	ctx := context.Background()
	p := &provision.P{DB: w.pool, Admin: noEnsure{}, Mount: "agent_orchestrator"}
	if err := p.Servers(ctx, "http://127.0.0.1:1/mcp"); err != nil { // memory connected: the project's memory step runs
		t.Fatal(err)
	}
	if failed := p.Project(ctx, "demo"); len(failed) > 0 {
		t.Fatal(failed)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "ao-p-demo.json")
	c, a := w.admin(t, true)
	a.Memory = &memory.Provisioner{Reader: w.bao.client(t, "rid-r", 0), Writer: w.bao.client(t, "rid-w", 0), Mount: "agent_orchestrator", Dir: dir}
	if code, body := post(c, "/memory/ensure", `{"namespace":"ao-p-demo","scope":"project"}`); code != 200 {
		t.Fatalf("ensure: %d %s", code, body)
	}
	raw, _ := os.ReadFile(out)
	var file struct {
		Tokens map[string]memory.Rights `json:"tokens"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("token file %s: %v", raw, err)
	}
	var names []string
	for _, r := range file.Tokens {
		names = append(names, r.Name+":"+r.LearnStatus+":"+map[bool]string{true: "verify"}[r.Verify])
	}
	sort.Strings(names)
	// every agent the product has (ao.agents, the seed's and the migrations' ones such as deputy-owner) gets a run token, and the owner the verify token
	want := []string{"owner::verify"}
	for _, a := range agentNames(t, w.pool) {
		want = append(want, a+":unverified:")
	}
	sort.Strings(want)
	if got := strings.Join(names, " "); got != strings.Join(want, " ") {
		t.Errorf("ao-p-demo's tokens: %q", got)
	}
	for _, ag := range []string{"engineer", "reviewer"} {
		v, err := a.Memory.Reader.Read(ctx, "agent_orchestrator", "memory/ao-p-demo", memory.RunField(ag))
		if err != nil || v == "" || strings.Contains(string(raw), v) {
			t.Errorf("%s's token is not in the vault, or its value is in the token file: %v", ag, err)
		}
	}
}

// agentNames is every agent of the product's database, sorted: the set a per-agent rule is judged against, never a list written into the test.
func agentNames(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT name FROM ao.agents ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

// A run that lacks its memory token is a configuration problem, so it blocks at once and its card links the page that makes the token.
func TestAMissingMemoryTokenIsAProblemThatNamesThePage(t *testing.T) {
	w, _ := memoryWorld(t, "rw")
	if _, err := w.pool.Exec(context.Background(), `DELETE FROM ao.secret_refs WHERE name='memory/ao-p-demo/run.engineer'`); err != nil {
		t.Fatal(err)
	}
	_, err := BuildGrant(context.Background(), w.pool, w.key)
	var pe *ready.ProblemError
	if !errors.As(err, &pe) || pe.Problem.Class != ready.Configuration || pe.Problem.Fix == nil || pe.Problem.Fix.Href != "/projects/demo#memory-tokens" {
		t.Fatalf("want the problem that names the project's page, got %v", err)
	}
}
