package broker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent_orchestrator/pkg/mcpreg"
)

// M5.4: a real target is an HTTPS MCP server behind HTTP Basic (an application password), and its answers come as a server-sent stream. The gateway presents the credential it holds, the
// agent never has it, ro shows read-class tools only, a tool the table has not seen starts as write, and every call is a tool_calls row that ends.
const targetUser, targetPass = "agent-user-ABC", "app pass WORD 0123 4567"

type tlsTarget struct {
	srv     *httptest.Server
	mu      sync.Mutex
	auth    []string
	ctypes  []string
	calls   []string
	runs    []string // the X-AO-Run header of every request
	badAuth int
}

func newTLSTarget(t *testing.T) *tlsTarget {
	tt := &tlsTarget{}
	s := mcp.NewServer(&mcp.Implementation{Name: "target", Version: "1"}, nil)
	obj := json.RawMessage(`{"type":"object"}`)
	for _, n := range []string{"get_page", "update_page", "brand_new_tool"} {
		n := n
		s.AddTool(&mcp.Tool{Name: n, Description: n, InputSchema: obj}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			tt.mu.Lock()
			tt.calls = append(tt.calls, n)
			tt.mu.Unlock()
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: n + " done"}}}, nil
		})
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true})
	tt.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte(targetUser+":"+targetPass))
		tt.mu.Lock()
		tt.auth = append(tt.auth, r.Header.Get("Authorization"))
		tt.runs = append(tt.runs, r.Header.Get(RunHeader))
		bad := r.Header.Get("Authorization") != want
		if bad {
			tt.badAuth++
		}
		tt.mu.Unlock()
		if bad {
			http.Error(w, "unauthorized", 401)
			return
		}
		rec := &ctypeRecorder{ResponseWriter: w, tt: tt}
		h.ServeHTTP(rec, r)
	}))
	t.Cleanup(tt.srv.Close)
	return tt
}

type ctypeRecorder struct {
	http.ResponseWriter
	tt   *tlsTarget
	done bool
}

func (c *ctypeRecorder) WriteHeader(code int) { c.note(); c.ResponseWriter.WriteHeader(code) }
func (c *ctypeRecorder) Write(b []byte) (int, error) {
	c.note()
	return c.ResponseWriter.Write(b)
}
func (c *ctypeRecorder) Flush() {
	c.note()
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (c *ctypeRecorder) note() {
	if !c.done {
		c.done = true
		c.tt.mu.Lock()
		c.tt.ctypes = append(c.tt.ctypes, c.ResponseWriter.Header().Get("Content-Type"))
		c.tt.mu.Unlock()
	}
}

func TestAGatewayReachesAnHTTPSTargetBehindBasicAuthAndReadsItsStream(t *testing.T) {
	tt := newTLSTarget(t)
	w := newWorld(t, opts{mode: "ro"})
	x := func(sql string, a ...any) {
		if _, err := w.pool.Exec(context.Background(), sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	w.bao.set("projects", "demo/site-mcp", map[string]any{"username": targetUser, "password": targetPass})
	x(`INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('site-user','projects/demo/site-mcp','username'), ('site-pass','projects/demo/site-mcp','password')`)
	x(`UPDATE ao.mcp_servers SET url=$1, auth_scheme='basic', user_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='site-user'), rw_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='site-pass'), ro_secret_ref_id=NULL, ro_strategy='gateway_allowlist' WHERE name='site'`, tt.srv.URL)
	x(`DELETE FROM ao.mcp_tools`)
	x(`INSERT INTO ao.mcp_tools(server_id, name, class) SELECT id, v.n, v.c FROM ao.mcp_servers, (VALUES ('get_page','read'),('update_page','write')) v(n,c) WHERE name='site'`)
	w.serve()
	pool := x509.NewCertPool()
	pool.AddCert(tt.srv.Certificate())
	w.b.UpstreamTLS = &tls.Config{RootCAs: pool}
	cs := w.session("site")
	got := toolNames(t, cs)
	if len(got) != 1 || got[0] != "get_page" {
		t.Fatalf("a read-only run is shown the read-class tools only: %v (a tool the table has not seen, brand_new_tool, starts as write)", got)
	}
	res, err := callTool(t, cs, "get_page", map[string]any{})
	if err != nil || res.IsError || !strings.Contains(textOf(res), "get_page done") {
		t.Fatalf("get_page through the gateway: %v %v", err, res)
	}
	for _, bad := range []string{"update_page", "brand_new_tool"} {
		if r, err := callTool(t, cs, bad, map[string]any{}); err == nil && !r.IsError {
			t.Errorf("%s was served to a read-only run", bad)
		}
	}
	tt.mu.Lock()
	defer tt.mu.Unlock()
	if tt.badAuth != 0 {
		t.Fatalf("the target refused %d calls: the gateway must present Basic user:password (%v)", tt.badAuth, tt.auth)
	}
	for _, c := range tt.calls {
		if c != "get_page" {
			t.Errorf("the target was called with %s by a read-only run", c)
		}
	}
	// B1 fix 1: the gateway names the calling run to the back end (the broker knows it from the socket), so the app's own server can bind a call to its run
	for _, r := range tt.runs {
		if r != fmt.Sprint(w.runID) {
			t.Errorf("a request to the back end named run %q, want %d (%v)", r, w.runID, tt.runs)
			break
		}
	}
	sse := false
	for _, ct := range tt.ctypes {
		if strings.HasPrefix(ct, "text/event-stream") {
			sse = true
		}
	}
	if !sse {
		t.Errorf("the target answered with %v, never as a server-sent stream: the test proves nothing about SSE", tt.ctypes)
	}
	if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND server='site' AND tool='get_page' AND status='ok' AND millis IS NOT NULL)`, w.runID); n != "1" {
		t.Errorf("the call is one finished tool_calls row, got %s", n)
	}
	if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND status='sent')`, w.runID); n != "0" {
		t.Errorf("%s calls are still `sent`: every call must end", n)
	}
	if n := w.q(`(SELECT class FROM ao.mcp_tools t JOIN ao.mcp_servers s ON s.id=t.server_id WHERE s.name='site' AND t.name='brand_new_tool')`); n != "write" {
		t.Errorf("a tool the table had not seen starts as write, got %q", n)
	}
	if raw := w.q(`(SELECT grant_json::text FROM ao.runs WHERE id=$1)`, w.runID); strings.Contains(raw, targetPass) || strings.Contains(raw, targetUser) {
		t.Errorf("the grant (what the run's record holds) carries the credential")
	}
	// Slice 5 review F4: a Basic credential is the user name AND the password; both are secrets, so an argument that carries either is stored without it
	tt.mu.Unlock()
	callTool(t, cs, "get_page", map[string]any{"user": "I am " + targetUser, "pass": "and " + targetPass})
	tt.mu.Lock()
	if args := w.q(`(SELECT string_agg(args_redacted::text, ' ') FROM ao.tool_calls WHERE run_id=$1 AND tool='get_page')`, w.runID); strings.Contains(args, targetUser) || strings.Contains(args, targetPass) {
		t.Errorf("the stored arguments carry the Basic credential: %s", args)
	}
}

// M5.4, the design's binding (4.2): a node lists server SLOTS (`target`), the project fills them (env_versions.slots: slot to server), and a run is granted the servers of the slots ITS node lists.
// An environment is shared by every project, so a server of one project's target cannot be listed on it. A node that does not list the slot has no such server.
func TestARunIsGrantedTheServersOfTheSlotsItsNodeListsFromItsProject(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	ctx := context.Background()
	x := func(sql string, a ...any) {
		if _, err := w.pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	names := func() string {
		g, err := BuildGrant(ctx, w.pool, w.key)
		if err != nil {
			t.Fatal(err)
		}
		var n []string
		for _, s := range g.Servers {
			if !strings.HasSuffix(s.Name, "_memory") {
				n = append(n, s.Name)
			}
		}
		return strings.Join(n, ",")
	}
	x(`UPDATE ao.env_versions SET mcp_server_ids='{}'`) // the environment lists no server at all
	x(`UPDATE ao.runs SET workflow_version_id=(SELECT wv.id FROM ao.workflow_versions wv JOIN ao.workflows wf ON wf.id=wv.workflow_id WHERE wf.slug='software' ORDER BY wv.id DESC LIMIT 1), node_id='n3' WHERE id=$1`, w.runID)
	if got := names(); got != "" {
		t.Fatalf("the project fills no slot yet: no server, got %q", got)
	}
	putTarget(t, w, true)
	if got := names(); got != "site" {
		t.Fatalf("n3 lists the slot `target` and the project fills it with `site`: want site, got %q", got)
	}
	x(`UPDATE ao.runs SET node_id='n20' WHERE id=$1`, w.runID) // Live check lists the browser only
	if got := names(); got != "" {
		t.Fatalf("a node that does not list the slot has no such server, got %q", got)
	}
	x(`UPDATE ao.runs SET node_id='n7' WHERE id=$1`, w.runID) // the gate's own review run lists it too
	if got := names(); got != "site" {
		t.Fatalf("the agent gate's review run lists the slot: want site, got %q", got)
	}
}

// The same gateway against the REAL target copy's MCP over HTTPS (backlog M5.4): skipped unless the root half (ci/box/M5.4.sh) hands the three values in by environment (never an argument). Only
// READ tools are called; the dangerous one (execute-ability) is shown or hidden by the env's flag and is never called.
func TestTheGatewayReachesTheRealTargetMCP(t *testing.T) {
	url, user, pass := os.Getenv("TARGET_MCP_URL"), os.Getenv("TARGET_MCP_USER"), os.Getenv("TARGET_MCP_PASS")
	if url == "" || user == "" || pass == "" {
		if os.Getenv("AO_REQUIRE_TARGET") == "1" {
			t.Fatal("TARGET_MCP_URL, TARGET_MCP_USER and TARGET_MCP_PASS are not set: the M5.4 root half requires them")
		}
		t.Skip("no target credentials")
	}
	const disc, info, exec = "mcp-adapter-discover-abilities", "mcp-adapter-get-ability-info", "mcp-adapter-execute-ability"
	for _, mode := range []string{"ro", "rw"} {
		for _, danger := range []bool{false, true} {
			if mode == "ro" && danger {
				continue
			}
			w := newWorld(t, opts{mode: mode, dangerous: danger})
			x := func(sql string, a ...any) {
				if _, err := w.pool.Exec(context.Background(), sql, a...); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			w.bao.set("projects", "demo/site-mcp", map[string]any{"username": user, "password": pass})
			x(`INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('site-user','projects/demo/site-mcp','username'), ('site-pass','projects/demo/site-mcp','password')`)
			x(`UPDATE ao.mcp_servers SET url=$1, auth_scheme='basic', user_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='site-user'), rw_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='site-pass'), ro_secret_ref_id=NULL, ro_strategy='gateway_allowlist' WHERE name='site'`, url)
			x(`DELETE FROM ao.mcp_tools`)
			x(`INSERT INTO ao.mcp_tools(server_id, name, class) SELECT id, v.n, v.c FROM ao.mcp_servers, (VALUES ($1,'read'),($2,'read'),($3,'dangerous')) v(n,c) WHERE name='site'`, disc, info, exec)
			w.serve()
			cs := w.session("site")
			names := strings.Join(toolNames(t, cs), ",")
			want := disc + "," + info
			if mode == "rw" && danger {
				want += "," + exec
			}
			if got := sortedJoin(strings.Split(names, ",")); got != sortedJoin(strings.Split(want, ",")) {
				t.Fatalf("%s dangerous=%v: tools through the gateway %q, want %q", mode, danger, got, want)
			}
			res, err := callTool(t, cs, disc, map[string]any{})
			if err != nil || res.IsError || len(textOf(res)) < 20 {
				t.Fatalf("%s: %s through the gateway: %v %v", mode, disc, err, res)
			}
			if !danger || mode == "ro" {
				if r, err := callTool(t, cs, exec, map[string]any{}); err == nil && !r.IsError {
					t.Fatalf("%s dangerous=%v: execute-ability was served", mode, danger)
				}
			}
			if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND server='site' AND tool=$2 AND status='ok' AND allowed)`, w.runID, disc); n != "1" {
				t.Errorf("%s: the call is one allowed, finished tool_calls row, got %s", mode, n)
			}
			if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND status='sent')`, w.runID); n != "0" {
				t.Errorf("%s: %s calls never ended", mode, n)
			}
		}
	}
}

func sortedJoin(s []string) string { sort.Strings(s); return strings.Join(s, ",") }

// R3-1 of acceptance run 3: the owner makes the project's own site server in the Settings form. Nothing there says which tools it offers, so none is classed read and a read-only run gets none
// (the Live facts rule is never met). The gateway records every name it sees at tools/list (classify), the form lists those names with a class each, and the save writes those classes: the
// next read-only run is shown exactly the tools the owner classed read.
func TestAServerMadeInTheFormShowsItsOfferedToolsAndAReadOnlyRunGetsTheOnesClassedRead(t *testing.T) {
	tt := newTLSTarget(t)
	w := newWorld(t, opts{mode: "ro"})
	x := func(sql string, a ...any) {
		if _, err := w.pool.Exec(context.Background(), sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	w.bao.set("projects", "demo/site-mcp", map[string]any{"username": targetUser, "password": targetPass})
	x(`INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('site-user','projects/demo/site-mcp','username'), ('site-pass','projects/demo/site-mcp','password')`)
	x(`UPDATE ao.mcp_servers SET url=$1, auth_scheme='basic', user_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='site-user'), rw_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='site-pass'), ro_secret_ref_id=NULL, ro_strategy='gateway_allowlist', tools=NULL WHERE name='site'`, tt.srv.URL)
	x(`DELETE FROM ao.mcp_tools`) // as the owner's own server is made: no tool is known, none is classed
	w.serve()
	pool := x509.NewCertPool()
	pool.AddCert(tt.srv.Certificate())
	w.b.UpstreamTLS = &tls.Config{RootCAs: pool}
	if got := toolNames(t, w.session("site")); len(got) != 0 {
		t.Fatalf("a server nobody has classed gives a read-only run no tool: %v", got)
	}
	var site *mcpreg.Row
	rows, err := mcpreg.List(context.Background(), w.pool)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		if rows[i].Name == "site" {
			site = &rows[i]
		}
	}
	seen := map[string]string{}
	for _, s := range site.Seen {
		seen[s.Name] = s.Class
	}
	if len(seen) != 3 || seen["get_page"] != "write" || seen["update_page"] != "write" || seen["brand_new_tool"] != "write" {
		t.Fatalf("the form lists the names the server offered at the run's tools/list, each as write: %v", seen)
	}
	// the owner saves the form with get_page classed read (the form carries what it shows and the rest of the row as it was)
	var actor int64
	if err := w.pool.QueryRow(context.Background(), `SELECT id FROM ao.actors ORDER BY id LIMIT 1`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	if err := SaveMCPServer(context.Background(), w.pool, actor, mcpreg.Server{Name: "site", URL: tt.srv.URL, Auth: "basic", UserSecret: "site-user", Secret: "site-pass",
		Classes: map[string]string{"get_page": "read", "update_page": "write", "brand_new_tool": "write"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(6 * time.Second) // the gateway's list of the run is kept 5 s (frontTTL)
	got := toolNames(t, w.session("site"))
	if len(got) != 1 || got[0] != "get_page" {
		t.Fatalf("a read-only run is shown the tool the owner classed read, and only it: %v", got)
	}
}

// A run that is rw on a target the agents may only read is served that server as an ro run is: the write tool is not listed, and a direct call is refused and never reaches the back end.
func TestAnRwRunOnATargetTheAgentsMayOnlyReadIsServedItReadOnly(t *testing.T) {
	tt := newTLSTarget(t)
	w := newWorld(t, opts{mode: "rw"})
	x := func(sql string, a ...any) {
		if _, err := w.pool.Exec(context.Background(), sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	w.bao.set("projects", "demo/site-mcp", map[string]any{"username": targetUser, "password": targetPass})
	x(`INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('site-user','projects/demo/site-mcp','username'), ('site-pass','projects/demo/site-mcp','password')`)
	x(`UPDATE ao.mcp_servers SET url=$1, auth_scheme='basic', user_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='site-user'), rw_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='site-pass'), ro_secret_ref_id=NULL, ro_strategy='gateway_allowlist' WHERE name='site'`, tt.srv.URL)
	x(`DELETE FROM ao.mcp_tools`)
	x(`INSERT INTO ao.mcp_tools(server_id, name, class) SELECT id, v.n, v.c FROM ao.mcp_servers, (VALUES ('get_page','read'),('update_page','write')) v(n,c) WHERE name='site'`)
	x(`INSERT INTO ao.project_targets(project_id, name, may_change, tool_server_id) SELECT p.id, 'preview', false, m.id FROM ao.projects p, ao.mcp_servers m WHERE p.slug='demo' AND m.name='site'`)
	w.serve()
	pool := x509.NewCertPool()
	pool.AddCert(tt.srv.Certificate())
	w.b.UpstreamTLS = &tls.Config{RootCAs: pool}
	cs := w.session("site")
	if got := toolNames(t, cs); len(got) != 1 || got[0] != "get_page" {
		t.Fatalf("an rw run on a read-only target is shown the read tools only: %v", got)
	}
	if r, err := callTool(t, cs, "update_page", map[string]any{}); err == nil && !r.IsError {
		t.Error("update_page was served on a read-only target")
	}
	tt.mu.Lock()
	defer tt.mu.Unlock()
	for _, c := range tt.calls {
		if c == "update_page" {
			t.Errorf("the write reached the target")
		}
	}
}

// putTarget makes the server site a target of project demo (the project's targets, not the environment's slot answer, grant it to a node that names the slot target).
func putTarget(t *testing.T, w *world, mayChange bool) {
	t.Helper()
	if _, err := w.pool.Exec(context.Background(), `INSERT INTO ao.project_targets(project_id, name, may_change, tool_server_id) SELECT p.id, 'preview', $1, m.id FROM ao.projects p, ao.mcp_servers m WHERE p.slug='demo' AND m.name='site'`, mayChange); err != nil {
		t.Fatal(err)
	}
}
