package broker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/mcpreg"
)

// R3-1, the cause: the tool names of a server exist only after a run has seen them, so a new project's first read-only run gets no tool and loops. The owner's check of a server (the admin
// socket's POST /mcp/<server>/check, which the Settings form calls on a save and on "Check server") makes ONE tools/list with the credential a run would present and records the names, so the
// form can class them before any run. These go through the admin socket's HTTP, as the app does.

type checkAnswer struct {
	Tools   []string `json:"tools"`
	Problem string   `json:"problem"`
}

// siteWorld is the owner's own basic-auth site server (the HTTPS stand-in of M5.4) with no tool known and none classed, and the broker up with the admin socket. No run has asked for tools/list.
func siteWorld(t *testing.T) (w *world, tt *tlsTarget, check func() (int, checkAnswer)) {
	tt = newTLSTarget(t)
	w = newWorld(t, opts{mode: "ro"})
	x := func(sql string, a ...any) {
		if _, err := w.pool.Exec(context.Background(), sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	w.bao.set("projects", "demo/site-mcp", map[string]any{"username": targetUser, "password": targetPass})
	x(`INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('site-user','projects/demo/site-mcp','username'), ('site-pass','projects/demo/site-mcp','password')`)
	x(`UPDATE ao.mcp_servers SET url=$1, auth_scheme='basic', user_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='site-user'), rw_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='site-pass'), ro_secret_ref_id=NULL, ro_strategy='gateway_allowlist', tools=NULL WHERE name='site'`, tt.srv.URL)
	x(`DELETE FROM ao.mcp_tools`)
	w.serve()
	pool := x509.NewCertPool()
	pool.AddCert(tt.srv.Certificate())
	w.b.UpstreamTLS = &tls.Config{RootCAs: pool}
	c, _ := w.admin(t, false)
	check = func() (int, checkAnswer) {
		code, body := post(c, "/mcp/site/check", `{"project":"demo"}`)
		var a checkAnswer
		json.Unmarshal([]byte(body), &a)
		if code == 200 && a.Tools == nil && a.Problem == "" {
			a.Problem = "unreadable answer: " + body
		}
		return code, a
	}
	return
}

func TestTheCheckOfAServerRecordsItsOfferedToolsBeforeAnyRunAndAReadOnlyRunGetsTheOnesClassedRead(t *testing.T) {
	w, tt, check := siteWorld(t)
	code, a := check()
	if code != 200 || a.Problem != "" || sortedJoin(a.Tools) != "brand_new_tool,get_page,update_page" {
		t.Fatalf("the check answers with the names the server offers: %d %+v", code, a)
	}
	if n := w.q(`(SELECT string_agg(t.name||'='||t.class, ',' ORDER BY t.name) FROM ao.mcp_tools t JOIN ao.mcp_servers s ON s.id=t.server_id WHERE s.name='site')`); n != "brand_new_tool=write,get_page=write,update_page=write" {
		t.Fatalf("the offered names are recorded, each as write, before any run: %q", n)
	}
	tt.mu.Lock()
	for _, r := range tt.runs {
		if r != "0" {
			t.Errorf("the check names no run to the back end, got %q", r)
		}
	}
	if tt.badAuth != 0 || len(tt.auth) == 0 {
		t.Errorf("the check presents the same Basic credential a run does: %d refused of %d", tt.badAuth, len(tt.auth))
	}
	tt.mu.Unlock()
	rows, err := mcpreg.List(context.Background(), w.pool)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, r := range rows {
		if r.Name == "site" {
			seen = len(r.Seen)
		}
	}
	if seen != 3 {
		t.Fatalf("the form lists the 3 recorded names, got %d", seen)
	}
	// the owner classes get_page read on the form; the very first read-only run of the project is shown it, and only it
	var actor int64
	if err := w.pool.QueryRow(context.Background(), `SELECT id FROM ao.actors ORDER BY id LIMIT 1`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	if err := SaveMCPServer(context.Background(), w.pool, actor, mcpreg.Server{Name: "site", URL: tt.srv.URL, Auth: "basic", UserSecret: "site-user", Secret: "site-pass",
		Classes: map[string]string{"get_page": "read", "update_page": "write", "brand_new_tool": "write"}}); err != nil {
		t.Fatal(err)
	}
	got := toolNames(t, w.session("site"))
	if len(got) != 1 || got[0] != "get_page" {
		t.Fatalf("the first read-only run is shown the tool classed read on the form, and only it: %v", got)
	}
}

func TestTheCheckOfAServerThatRefusesOrDoesNotAnswerSaysSoInWords(t *testing.T) {
	w, _, check := siteWorld(t)
	c, _ := w.admin(t, false)
	w.bao.set("projects", "demo/site-mcp", map[string]any{"username": targetUser, "password": "a wrong password"})
	code, a := check()
	if code != 200 || len(a.Tools) != 0 || !strings.Contains(a.Problem, "refused the credential") || !strings.Contains(a.Problem, "site-pass") {
		t.Fatalf("a server that refuses the credential: %d %+v", code, a)
	}
	w.bao.set("projects", "demo/site-mcp", map[string]any{"username": targetUser, "password": targetPass})
	if _, err := w.pool.Exec(context.Background(), `UPDATE ao.mcp_servers SET url='http://127.0.0.1:1/mcp' WHERE name='site'`); err != nil { // not the port of a server just closed: another test's server gets it
		t.Fatal(err)
	}
	if code, a = check(); code != 200 || len(a.Tools) != 0 || !strings.Contains(a.Problem, "does not answer") {
		t.Fatalf("a server that is down: %d %+v", code, a)
	}
	if n := w.q(`(SELECT count(*) FROM ao.mcp_tools)`); n != "0" {
		t.Errorf("a failed check records no name, got %s", n)
	}
	if code, _ := post(c, "/mcp/no_such_server/check", `{"project":"demo"}`); code != 404 {
		t.Errorf("an unknown server: %d", code)
	}
}

// the readiness check of a read-only run: the project's target server (its slot) offers no tool classed read, so the run could call nothing of it. A configuration problem in words, so the
// card Blocks with the link to the form instead of the architect looping; the tool classed read on the form clears it.
func TestAReadOnlyRunOfAProjectWhoseTargetServerHasNoToolClassedReadIsAConfigurationProblem(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	putTarget(t, w, true)
	w.pool.Exec(context.Background(), `UPDATE ao.mcp_tools SET class='write'`)
	w.serve()
	ps := problemsOf(w.ready())
	if len(ps) != 1 || ps[0]["code"] != "mcp_no_read_tool" || ps[0]["class"] != "configuration" || !strings.Contains(ps[0]["text"].(string), "The tool server site has no tool classed read, so a read-only run could use none of it. Class its read tools on the tool server's page.") || ps[0]["fix"] == nil || ps[0]["fix"].(map[string]any)["href"] != "/integrations/tools/site" || ps[0]["fix"].(map[string]any)["label"] != "Open the tool server" {
		t.Fatalf("no tool classed read on the target server: %v", ps)
	}
	w.pool.Exec(context.Background(), `UPDATE ao.mcp_tools SET class='read' WHERE name='get_page'`)
	if ps := problemsOf(w.ready()); len(ps) != 0 {
		t.Fatalf("with a tool classed read the run is ready: %v", ps)
	}
	// a run whose environment version answers no target (the slots are pinned with the version the run started on, design v3 M4 §5): its servers are not asked
	w2 := newWorld(t, opts{mode: "ro"})
	w2.pool.Exec(context.Background(), `UPDATE ao.mcp_tools SET class='write'`)
	w2.serve()
	if ps := problemsOf(w2.ready()); len(ps) != 0 {
		t.Fatalf("a server no slot holds is not asked: %v", ps)
	}
}

// A target the agents may only read (project_targets.may_change false) is granted read-only in an rw step too: the run is then asked for a tool of it classed read, as an ro run is; a target
// they may change is not asked in an rw step.
func TestAnRwRunOnATargetTheAgentsMayOnlyReadNeedsAToolClassedRead(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name      string
		mayChange bool
		problem   bool
	}{{"read-only target", false, true}, {"target the agents may change", true, false}} {
		w := newWorld(t, opts{mode: "rw"})
		if _, err := w.pool.Exec(ctx, `INSERT INTO ao.project_targets(project_id, name, may_change, tool_server_id) SELECT p.id, 'preview', $1, m.id FROM ao.projects p, ao.mcp_servers m WHERE p.slug='demo' AND m.name='site'`, c.mayChange); err != nil {
			t.Fatal(err)
		}
		w.pool.Exec(ctx, `UPDATE ao.mcp_tools SET class='write'`)
		w.serve()
		ps := problemsOf(w.ready())
		if got := len(ps) == 1 && ps[0]["code"] == "mcp_no_read_tool"; got != c.problem || (!c.problem && len(ps) != 0) {
			t.Errorf("%s: %v", c.name, ps)
		}
	}
}

// FENCE: the broker used to apply the never list to no MCP server address, so a server registered at a never host was reachable by runs. Now dialServer (every upstream connection: a run's gateway
// and the owner's check) refuses it, and so does the save. Nothing reaches the back end. Red before the fix: the check connected and recorded the names.
func TestAServerAtANeverHostIsRefusedAtDialAndAtSave(t *testing.T) {
	w, tt, check := siteWorld(t)
	ctx := context.Background()
	if _, err := w.pool.Exec(ctx, `UPDATE ao.settings SET value='["127.0.0.1"]' WHERE key='egress_never_hosts'`); err != nil {
		t.Fatal(err)
	}
	code, a := check()
	if code != 200 || len(a.Tools) != 0 || !strings.Contains(a.Problem, "never list") {
		t.Fatalf("the owner's check of a server at a never host: %d %+v", code, a)
	}
	found := false
	for _, p := range problemsOf(w.ready()) {
		if p["code"] == "mcp_never_host" && p["class"] == "configuration" {
			found = true
		}
	}
	if !found {
		t.Errorf("a run's readiness does not say that its server is at a never host: %v", problemsOf(w.ready()))
	}
	tt.mu.Lock()
	if len(tt.auth) != 0 {
		t.Errorf("the broker connected to a server at a never host: %d requests", len(tt.auth))
	}
	tt.mu.Unlock()
	var actor int64
	if err := w.pool.QueryRow(ctx, `SELECT id FROM ao.actors ORDER BY id LIMIT 1`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	err := SaveMCPServer(ctx, w.pool, actor, mcpreg.Server{Name: "elsewhere", URL: "http://127.0.0.1:1/mcp"})
	var rf contract.Refusal
	if !errors.As(err, &rf) || !strings.Contains(rf.Text, "never list") || w.q(`(SELECT count(*) FROM ao.mcp_servers WHERE name='elsewhere')`) != "0" {
		t.Errorf("the save of a server at a never host: %v", err)
	}
	// a never list that cannot be read refuses, as the run start does
	w.pool.Exec(ctx, `UPDATE ao.settings SET value='"not a list"' WHERE key='egress_never_hosts'`)
	if code, a := check(); code != 200 || len(a.Tools) != 0 || a.Problem == "" {
		t.Errorf("an unreadable never list let the check through: %d %+v", code, a)
	}
	if err := SaveMCPServer(ctx, w.pool, actor, mcpreg.Server{Name: "elsewhere", URL: "http://192.0.2.1/mcp"}); err == nil {
		t.Error("an unreadable never list let a save through")
	}
}

// MCP tools/list carries annotations.readOnlyHint (spec 2025-03-26): a tool the server declares read-only starts classed read; any other starts as write (ro stays deny by default).
// An existing row is never touched, so the class the owner set on the server's form always wins.
func TestAToolTheServerDeclaresReadOnlyStartsClassedReadAndTheOwnersClassWins(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	w.serve()
	ctx := context.Background()
	w.pool.Exec(ctx, `DELETE FROM ao.mcp_tools`)
	w.pool.Exec(ctx, `INSERT INTO ao.mcp_tools(server_id, name, class) SELECT id, 'owner_wrote', 'write' FROM ao.mcp_servers WHERE name='site'`)
	yes, no := true, false
	tools := []*mcp.Tool{
		{Name: "declared_read", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: yes}},
		{Name: "declared_write", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: no}},
		{Name: "no_annotations"},
		{Name: "owner_wrote", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: yes}},
	}
	got, err := w.b.recordTools(ctx, "site", tools)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"declared_read": "read", "declared_write": "write", "no_annotations": "write", "owner_wrote": "write"}
	for n, c := range want {
		if got[n] != c {
			t.Errorf("tool %s: class %q, want %q", n, got[n], c)
		}
	}
}
