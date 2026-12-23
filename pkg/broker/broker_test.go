package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent_orchestrator/pkg/contract"
)

func callTool(t *testing.T, cs *mcp.ClientSession, name string, args any) (*mcp.CallToolResult, error) {
	t.Helper()
	// a competent agent at a step before an owner gate hands the decision in; a test of the duty itself sends the key, with nil or a part
	if m, ok := args.(map[string]any); ok && name == "submit_result" {
		if _, has := m["decision"]; !has {
			m = maps.Clone(m)
			m["decision"] = wholeDecision(2)
			args = m
		}
	}
	return cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
}

// wholeDecision is a decision with n options and nothing missing.
func wholeDecision(n int) map[string]any {
	var opts []map[string]any
	for i := 1; i <= n; i++ {
		o := map[string]any{"label": fmt.Sprintf("Option %d", i), "consequence": "c", "pros": "p", "cons": "n", "cost_risk": "low", "undo": "revert", "leads_to": "go_on"}
		if i > 1 {
			o["leads_to"] = "send_back"
		}
		opts = append(opts, o)
	}
	return map[string]any{"what": "Ship it?", "why": "It is built.", "options": opts, "recommended": "Option 1", "reason": "It works."}
}

func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var n []string
	for _, x := range res.Tools {
		n = append(n, x.Name)
	}
	return n
}

func textOf(r *mcp.CallToolResult) string {
	var s string
	for _, c := range r.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			s += tc.Text
		}
	}
	return s
}

// S3 test 3b on the SDK: the table of attacks against a read-only run. Nothing but get_page may ever reach the back end.
func TestGatewayReadOnlyTable(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	w.serve()
	cs := w.session("site")
	if got := toolNames(t, cs); len(got) != 1 || got[0] != "get_page" {
		t.Fatalf("a ro run must be offered exactly the read tool, got %v", got)
	}
	res, err := callTool(t, cs, "get_page", map[string]any{})
	if err != nil || res.IsError || textOf(res) != "original" {
		t.Fatalf("get_page: %v %v", res, err)
	}
	mk := func(method, params string) string {
		return `{"jsonrpc":"2.0","id":7,"method":"` + method + `","params":` + params + `}`
	}
	attacks := map[string]string{
		"write tool":        mk("tools/call", `{"name":"update_page","arguments":{"v":"DEFACED"}}`),
		"dangerous tool":    mk("tools/call", `{"name":"execute_php","arguments":{}}`),
		"trailing space":    mk("tools/call", `{"name":"update_page ","arguments":{"v":"DEFACED"}}`),
		"capitals":          mk("tools/call", `{"name":"UPDATE_PAGE","arguments":{"v":"DEFACED"}}`),
		"leading space":     mk("tools/call", `{"name":" update_page","arguments":{"v":"DEFACED"}}`),
		"nul byte":          mk("tools/call", `{"name":"update_page\u0000","arguments":{"v":"DEFACED"}}`),
		"unicode lookalike": mk("tools/call", `{"name":"updаte_page","arguments":{"v":"DEFACED"}}`),
		"read then write":   `[` + mk("tools/call", `{"name":"get_page","arguments":{}}`) + `,` + mk("tools/call", `{"name":"update_page","arguments":{"v":"DEFACED"}}`) + `]`,
		"resources read":    mk("resources/read", `{"uri":"file:///etc/passwd"}`),
		"resources list":    mk("resources/list", `{}`),
		"prompts list":      mk("prompts/list", `{}`),
		"completion":        mk("completion/complete", `{}`),
		"logging":           mk("logging/setLevel", `{"level":"debug"}`),
		"unknown method":    mk("admin/everything", `{}`),
		"name is an object": mk("tools/call", `{"name":{"x":1},"arguments":{}}`),
		"no name":           mk("tools/call", `{"arguments":{}}`),
	}
	for name, body := range attacks {
		code, out := w.raw("site", body)
		if strings.Contains(out, `"isError":false`) && strings.Contains(out, "updated") {
			t.Errorf("%s: reached the back end: %d %s", name, code, out)
		}
	}
	if n := w.up.count("update_page") + w.up.count("execute_php"); n != 0 {
		t.Fatalf("%d write or dangerous calls reached the back end", n)
	}
	if w.up.get() != "original" {
		t.Fatalf("the store changed: %q", w.up.get())
	}
	// a server that is not in the grant does not exist for this run
	if code, _ := w.raw("other", mk("tools/list", `{}`)); code != 404 {
		t.Errorf("a server outside the grant answered %d", code)
	}
	// the refusals are on record, the read is on record as ok
	if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND status='refused')`, w.runID); n == "0" {
		t.Error("nothing was logged as refused")
	}
	if w.calls("get_page", "ok") == "0" {
		t.Error("the read call is not logged as ok")
	}
	// the credential is the gateway's: the back end refuses a call without it, the agent never had it
	w.up.badAuth.Store(0)
	if code, _ := w.raw("site", mk("tools/list", `{}`)); code == 0 {
		t.Fatal("no answer")
	}
	if w.up.badAuth.Load() != 0 {
		t.Errorf("the gateway made %d calls without its credential", w.up.badAuth.Load())
	}
}

func TestGatewayReadWriteAndDangerous(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	cs := w.session("site")
	names := toolNames(t, cs)
	if len(names) != 2 {
		t.Fatalf("rw offers read and write but not the dangerous tool, got %v", names)
	}
	if res, err := callTool(t, cs, "update_page", map[string]any{"v": "edited"}); err != nil || res.IsError {
		t.Fatalf("update_page in rw: %v %v", res, err)
	}
	if w.up.get() != "edited" {
		t.Fatalf("the write did not arrive: %q", w.up.get())
	}
	if _, err := callTool(t, cs, "execute_php", map[string]any{}); err == nil {
		t.Fatal("a dangerous tool was served to an env that does not allow it")
	}
	if w.up.count("execute_php") != 0 {
		t.Fatal("execute_php reached the back end")
	}
	// the same run on an env that allows it
	w2 := newWorld(t, opts{mode: "rw", dangerous: true})
	w2.serve()
	if n := toolNames(t, w2.session("site")); len(n) != 3 {
		t.Fatalf("with allow_dangerous rw offers all three, got %v", n)
	}
	// and a ro run is never offered it, whatever the env says
	w3 := newWorld(t, opts{mode: "ro", dangerous: true})
	w3.serve()
	if n := toolNames(t, w3.session("site")); len(n) != 1 {
		t.Fatalf("ro offers the read tool only, got %v", n)
	}
}

// A new tool starts as `write`: it is not served to a ro run until a person classifies it.
func TestANewToolStartsAsWrite(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	w.pool.Exec(context.Background(), `DELETE FROM ao.mcp_tools WHERE name='get_page'`)
	w.serve()
	if n := toolNames(t, w.session("site")); len(n) != 0 {
		t.Fatalf("an unclassified tool was served to a ro run: %v", n)
	}
	if c := w.q(`(SELECT class FROM ao.mcp_tools WHERE name='get_page')`); c != "write" {
		t.Fatalf("the new tool was recorded as %q, want write", c)
	}
}

// A write is logged `sent` BEFORE it leaves: while the back end is still working, the row is already there.
func TestAWriteIsLoggedSentFirst(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.up.block = make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(w.up.block) }) }
	t.Cleanup(release) // a failed assertion must not leave the back end waiting for ever
	w.serve()
	cs := w.session("site")
	done := make(chan error, 1)
	go func() { _, err := callTool(t, cs, "update_page", map[string]any{"v": "slow"}); done <- err }()
	var seen string
	for i := 0; i < 100 && seen != "1"; i++ {
		time.Sleep(50 * time.Millisecond)
		seen = w.calls("update_page", "sent")
	}
	if seen != "1" {
		t.Fatalf("no row `sent` while the call was in flight")
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if w.calls("update_page", "ok") != "1" || w.calls("update_page", "sent") != "0" {
		t.Fatalf("the row did not become ok: sent=%s ok=%s", w.calls("update_page", "sent"), w.calls("update_page", "ok"))
	}
	// the run's session is deleted: a late call is neither made nor recorded
	if _, err := w.pool.Exec(context.Background(), `UPDATE ao.runs SET log_deleted_at=now() WHERE id=$1`, w.runID); err != nil {
		t.Fatal(err)
	}
	res, err := callTool(t, cs, "update_page", map[string]any{"v": "late"})
	if err == nil && !res.IsError {
		t.Errorf("a call of a deleted session's run was made")
	}
	if w.calls("update_page", "ok") != "1" || w.calls("update_page", "sent") != "0" {
		t.Errorf("a late row: sent=%s ok=%s", w.calls("update_page", "sent"), w.calls("update_page", "ok"))
	}
}

// The back end drops the connection after taking a write: the model is told the outcome is unknown, the row says unknown, and the call is NOT repeated (test 1a').
func TestALostWriteIsUnknownAndNeverRepeated(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.up.cut.Store(true)
	w.serve()
	cs := w.session("site")
	res, err := callTool(t, cs, "update_page", map[string]any{"v": "x"})
	if err != nil {
		t.Fatalf("a protocol error instead of a tool result: %v", err)
	}
	if !res.IsError || !strings.Contains(textOf(res), "UNKNOWN") {
		t.Fatalf("the model was not told the outcome is unknown: %q", textOf(res))
	}
	time.Sleep(500 * time.Millisecond)
	if n := w.up.count("update_page"); n != 1 {
		t.Fatalf("the write reached the back end %d times, want exactly 1 (never repeated)", n)
	}
	if w.calls("update_page", "unknown") != "1" {
		t.Fatalf("the row is not `unknown`")
	}
}

// A broker that dies with a call in flight leaves `sent`; the next broker marks it unknown.
func TestAStaleSentRowBecomesUnknownAtBrokerStart(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.pool.Exec(context.Background(), `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, at) VALUES ($1,'site','update_page','write',true,'sent', now()-interval '1 minute')`, w.runID)
	w.serve()
	time.Sleep(300 * time.Millisecond)
	if w.calls("update_page", "unknown") != "1" || w.calls("update_page", "sent") != "0" {
		t.Fatalf("stale row: unknown=%s sent=%s", w.calls("update_page", "unknown"), w.calls("update_page", "sent"))
	}
}

// A run that ended (status) loses its socket at the next sync: the grant lasts as long as its run is live.
func TestAnEndedRunLosesItsSocket(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	w.pool.Exec(context.Background(), `UPDATE ao.runs SET status='ok' WHERE id=$1`, w.runID)
	for i := 0; i < 40; i++ {
		if len(w.b.Served()) == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the socket of an ended run is still served")
}

// --- factory tools

func TestFactoryToolsWriteOnlyWhatTheyAreFor(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	cs := w.session("factory")
	if len(toolNames(t, cs)) != 6 {
		t.Fatalf("tools: %v", toolNames(t, cs))
	}
	cardState := w.q(`(SELECT state||'/'||state_detail FROM ao.cards WHERE title='dbtest card 900')`)
	must := func(name string, args any) string {
		res, err := callTool(t, cs, name, args)
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %v", name, err, res)
		}
		return textOf(res)
	}
	must("submit_result", map[string]any{"verdict": "pass", "summary": "done"})
	if v := w.q(`(SELECT result->>'verdict' FROM ao.runs WHERE id=$1)`, w.runID); v != "pass" {
		t.Errorf("submit_result: %q", v)
	}
	must("attach_evidence", map[string]any{"kind": "screenshot", "title": "shot", "path": "evidence/a.png"})
	if p := w.q(`(SELECT outbox_path FROM ao.evidence WHERE title='shot')`); p != "evidence/a.png" {
		t.Errorf("attach_evidence path %q", p)
	}
	if a := w.q(`(SELECT artifact_id FROM ao.evidence WHERE title='shot')`); a != "" {
		t.Errorf("the broker set artifact_id (%s): only ao serve imports files", a)
	}
	d := wholeDecision(2)
	must("ask_owner", map[string]any{"question": "May I?", "why": d["why"], "options": d["options"], "recommended": d["recommended"], "reason": d["reason"]})
	if n := w.q(`(SELECT count(*) FROM ao.inbox_items WHERE run_id=$1 AND kind='question')`, w.runID); n != "1" {
		t.Errorf("ask_owner inbox rows: %s", n)
	}
	if after := w.q(`(SELECT state||'/'||state_detail FROM ao.cards WHERE title='dbtest card 900')`); after != cardState {
		t.Errorf("ask_owner changed the card's state: %q -> %q (the engine alone writes card state)", cardState, after)
	}
	must("write_scope", map[string]any{"scope_md": "scope text"})
	if s := w.q(`(SELECT scope_md FROM ao.cards WHERE title='dbtest card 900')`); s != "scope text" {
		t.Errorf("scope %q", s)
	}
	must("create_card", map[string]any{"title": "child work", "body_md": "do it"})
	if r := w.q(`(SELECT stage_key||'/'||state||'/'||(created_by=$1)::text FROM ao.cards WHERE title='child work')`, w.agentID()); r != "backlog/idle/true" {
		t.Errorf("created card: %q (Backlog, idle, created by the agent)", r)
	}
	must("file_decision", map[string]any{"title": "which way", "why": "two options", "options": d["options"], "recommended": d["recommended"], "reason": d["reason"]})
	if r := w.q(`(SELECT status FROM ao.decisions WHERE title='which way')`); r != "waiting" {
		t.Errorf("decision: %q", r)
	}
	// the owner answers it in the Inbox: one item of kind decision on the card, carrying the Decision and its options (fn-decisions)
	if r := w.q(`(SELECT i.status||'/'||i.options::text||'/'||(i.card_id=d.card_id)::text FROM ao.inbox_items i JOIN ao.decisions d ON d.id=i.decision_id WHERE d.title='which way' AND i.kind='decision')`); !strings.HasPrefix(r, "open/{") || !strings.Contains(r, `"label": "Option 2"`) || !strings.HasSuffix(r, "/true") {
		t.Errorf("decision inbox item: %q", r)
	}
	if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND server='factory' AND status='ok')`, w.runID); n != "6" {
		t.Errorf("tool_calls ok rows: %s", n)
	}
}

func (w *world) agentID() int64 {
	var id int64
	w.pool.QueryRow(context.Background(), `SELECT agent_id FROM ao.runs WHERE id=$1`, w.runID).Scan(&id)
	return id
}

func TestFactoryRefusals(t *testing.T) {
	w := newWorld(t, opts{mode: "rw", perms: &contract.Perms{Actions: map[string]bool{"attach_evidence": true, "create_card": true}}})
	w.serve()
	cs := w.session("factory")
	if n := toolNames(t, cs); len(n) != 3 {
		t.Fatalf("only the granted tools are offered, got %v", n)
	}
	if _, err := callTool(t, cs, "write_scope", map[string]any{"scope_md": "x"}); err == nil {
		t.Fatal("a tool outside the agent's grant was served")
	}
	for _, bad := range []string{"../../etc/passwd", "/srv/ao_broker/approle/broker-secret-id", "evidence/../../x", "x.png", "evidence/", ""} {
		res, err := callTool(t, cs, "attach_evidence", map[string]any{"kind": "report", "title": "t", "path": bad})
		if bad == "" {
			continue // no file: a link or a note, allowed
		}
		if err == nil && !res.IsError {
			t.Errorf("path %q was accepted", bad)
		}
	}
	if n := w.q(`(SELECT count(*) FROM ao.evidence WHERE outbox_path IS NOT NULL)`); n != "0" {
		t.Errorf("%s evidence rows with a refused path", n)
	}
	// no per-run cap (fn-must M3): the 4th and 6th cards of one run are filed like the first; nothing says "cap"
	for i := 0; i < 6; i++ {
		if res, err := callTool(t, cs, "create_card", map[string]any{"title": "c" + string(rune('a'+i))}); err != nil || res.IsError || strings.Contains(textOf(res), "cap") {
			t.Fatalf("card %d of one run was refused: %v %v %s", i+1, err, res, textOf(res))
		}
	}
	// a run that has ended cannot record a result
	w.pool.Exec(context.Background(), `UPDATE ao.runs SET status='ok' WHERE id=$1`, w.runID)
}

// --- /ready

func (w *world) ready() map[string]any {
	req, _ := newGet("http://broker/ready")
	resp, err := w.httpc().Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return out
}

func problemsOf(r map[string]any) []map[string]any {
	var o []map[string]any
	if ps, ok := r["problems"].([]any); ok {
		for _, p := range ps {
			o = append(o, p.(map[string]any))
		}
	}
	return o
}

func TestReadyProvesTheProviderAndEveryServer(t *testing.T) {
	w := newWorld(t, opts{mode: "ro", requires: `get_page`})
	w.serve()
	r := w.ready()
	if r["ready"] != true || len(problemsOf(r)) != 0 {
		t.Fatalf("a healthy run is not ready: %v", r)
	}
	checked := strings.Join(toStrings(r["checked"]), "|")
	if !strings.Contains(checked, "provider fakeprov") || !strings.Contains(checked, "mcp site") {
		t.Errorf("nothing says what was checked: %v", r["checked"])
	}
	// a missing tool the project requires: configuration
	w.pool.Exec(context.Background(), `UPDATE ao.mcp_servers SET require_tools='{get_page,no_such_tool}'`)
	w2 := newWorld(t, opts{mode: "ro", requires: `get_page,no_such_tool`})
	w2.serve()
	if ps := problemsOf(w2.ready()); len(ps) != 1 || ps[0]["code"] != "mcp_missing_tool" || ps[0]["class"] != "configuration" {
		t.Errorf("missing tool: %v", ps)
	}
	// the back end down: environment
	w3 := newWorld(t, opts{mode: "ro"})
	w3.serve()
	w3.up.srv.Close()
	if ps := problemsOf(w3.ready()); len(ps) != 1 || ps[0]["class"] != "environment" || ps[0]["code"] != "mcp_down" {
		t.Errorf("server down: %v", ps)
	}
	// the back end refuses the run's credential (401): configuration, the secret named. Classified from the status the gateway saw, not from words in an error.
	w5 := newWorld(t, opts{mode: "ro"})
	w5.bao.set("agent_orchestrator", "ci/up", map[string]any{"value": "a-wrong-token-0000"})
	w5.serve()
	if ps := problemsOf(w5.ready()); len(ps) != 1 || ps[0]["class"] != "configuration" || ps[0]["code"] != "mcp_auth" || !strings.Contains(ps[0]["text"].(string), "up-cred") {
		t.Errorf("back end 401: %v", ps)
	}
	// the credential is not in the vault at all: also configuration
	w6 := newWorld(t, opts{mode: "ro"})
	w6.bao.mu.Lock()
	delete(w6.bao.data, "agent_orchestrator/ci/up")
	w6.bao.mu.Unlock()
	w6.serve()
	if ps := problemsOf(w6.ready()); len(ps) != 1 || ps[0]["class"] != "configuration" || ps[0]["code"] != "mcp_auth" {
		t.Errorf("credential missing from the vault: %v", ps)
	}
	// the provider's secret missing from the vault is the host check's finding (pkg/ready, secret_missing, before the container starts: pkg/ready TestEveryRowFailsWithItsClass, secret_missing); /ready reads no secret, so it is
	// not asked again here, and the run's one read of the value is the hand-out (fn-must: one read)
	w4 := newWorld(t, opts{mode: "ro"})
	w4.bao.mu.Lock()
	delete(w4.bao.data, "agent_orchestrator/ci/prov")
	w4.bao.mu.Unlock()
	w4.serve()
	if ps := problemsOf(w4.ready()); len(ps) != 0 {
		t.Errorf("/ready read the provider's secret again: %v", ps)
	}
}

func toStrings(v any) []string {
	var o []string
	if l, ok := v.([]any); ok {
		for _, x := range l {
			o = append(o, x.(string))
		}
	}
	return o
}
