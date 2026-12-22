package broker

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A credentialed tool-server call of an attended run is stored as a proposal and never reaches the back end (not a read, not a write); the broker does this as its own database role.
// Do it (RunProposal, after the app claimed the row) sends exactly one call, with the credential the broker holds, and a second run of the same row sends nothing.
func TestAnAttendedCallIsHeldNotSentAndDoItSendsItOnceWithTheCredential(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	var chatID int64
	if err := w.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, a.id FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`).Scan(&chatID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pool.Exec(ctx, `UPDATE ao.runs SET chat_id=$2, attended=true, open_egress=true WHERE id=$1`, w.runID, chatID); err != nil {
		t.Fatal(err)
	}
	cfg, _ := pgxpool.ParseConfig(w.dsn)
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error { _, err := c.Exec(ctx, `SET ROLE ao_broker`); return err }
	bp, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bp.Close)
	g, err := BuildGrant(ctx, w.pool, w.key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordGrant(ctx, w.pool, g, w.dir); err != nil {
		t.Fatal(err)
	}
	w.b = &Broker{Pool: bp, Vault: w.bao.client(t, "rid-r", 0), Poll: 200 * time.Millisecond}
	bctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	go w.b.Run(bctx)
	w.waitSocket()

	cs := w.session("site")
	for _, call := range []struct{ tool, args string }{{"update_page", `{"v":"injected"}`}, {"get_page", `{}`}} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: call.tool, Arguments: map[string]any{"v": "injected"}})
		if err != nil || res.IsError || !strings.HasPrefix(res.Content[0].(*mcp.TextContent).Text, "proposed; waiting for the owner") {
			t.Fatalf("%s: %+v %v", call.tool, res, err)
		}
	}
	if n := len(w.up.calls); n != 0 || w.up.get() != "original" {
		t.Fatalf("the back end ran %v, store %q: a held call was sent", w.up.calls, w.up.get())
	}
	var id int64
	var source, name, tool, status, args string
	if err := w.pool.QueryRow(ctx, `SELECT id, source, name, tool, status, args::text FROM ao.proposals WHERE chat_id=$1 AND tool='update_page'`, chatID).Scan(&id, &source, &name, &tool, &status, &args); err != nil {
		t.Fatal(err)
	}
	if source != "toolserver" || name != "site" || status != "pending" || !strings.Contains(args, "injected") {
		t.Errorf("the row: %s %s %s %s", source, name, status, args)
	}
	if got := w.q(`(SELECT count(*) FROM ao.proposals WHERE chat_id=$1)`, chatID); got != "2" {
		t.Errorf("%s proposals, want 2", got)
	}
	// not claimed yet: the broker will not run it
	if _, err := w.b.RunProposal(ctx, id); err == nil {
		t.Fatal("a pending proposal was run")
	}
	w.pool.Exec(ctx, `UPDATE ao.proposals SET status='running' WHERE id=$1`, id) // the app's claim on Do it
	out, err := w.b.RunProposal(ctx, id)
	if err != nil || out != "updated" {
		t.Fatalf("%q %v", out, err)
	}
	if w.up.count("update_page") != 1 || w.up.get() != "injected" || w.up.bearer.Load() != "Bearer "+upstreamToken {
		t.Errorf("sent %d times, store %q, credential %v", w.up.count("update_page"), w.up.get(), w.up.bearer.Load())
	}
	w.pool.Exec(ctx, `UPDATE ao.proposals SET status='done' WHERE id=$1`, id)
	if _, err := w.b.RunProposal(ctx, id); err == nil || w.up.count("update_page") != 1 {
		t.Errorf("a decided proposal ran again: %v (%d sends)", err, w.up.count("update_page"))
	}
}

// An attended run with no chat has nowhere to show a proposal: the call is refused in words, not reported as proposed and lost.
func TestAnAttendedCallWithNoChatIsRefusedNotLost(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.pool.Exec(context.Background(), `UPDATE ao.runs SET attended=true, open_egress=true WHERE id=$1`, w.runID)
	w.serve()
	res, err := w.session("site").CallTool(context.Background(), &mcp.CallToolParams{Name: "update_page", Arguments: map[string]any{"v": "x"}})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "could not be held") || len(w.up.calls) != 0 {
		t.Fatalf("%+v %v %v", res, err, w.up.calls)
	}
}

// A memory mount (a Keeps server): recall-like reads are served to an attended run, its writes (learn, fact_add, feedback, retire, purge: every non-read tool) are held, so what the run read on
// the web is never written into memory without the owner's click.
func TestAnAttendedRunReadsMemoryButItsMemoryWritesAreHeld(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	var chatID int64
	w.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, a.id FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`).Scan(&chatID)
	w.pool.Exec(ctx, `UPDATE ao.runs SET chat_id=$2, attended=true, open_egress=true WHERE id=$1`, w.runID, chatID)
	w.pool.Exec(ctx, `UPDATE ao.mcp_servers SET keeps=true WHERE name='site'`)         // the "site" server stands for a memory mount: get_page is its read (recall), update_page its write (learn)
	w.pool.Exec(ctx, `UPDATE ao.mcp_tools SET owner_class=true WHERE name='get_page'`) // the owner classed recall read (the seed does)
	w.serve()
	cs := w.session("site")
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_page", Arguments: map[string]any{}})
	if err != nil || res.IsError || res.Content[0].(*mcp.TextContent).Text != "original" || w.up.count("get_page") != 1 {
		t.Fatalf("the memory read was held or failed: %+v %v", res, err)
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "update_page", Arguments: map[string]any{"v": "poisoned"}})
	if err != nil || res.IsError || !strings.HasPrefix(res.Content[0].(*mcp.TextContent).Text, "proposed") || w.up.count("update_page") != 0 || w.up.get() != "original" {
		t.Fatalf("the memory write was not held: %+v %v (%v)", res, err, w.up.calls)
	}
	if got := w.q(`(SELECT count(*) FROM ao.proposals WHERE chat_id=$1 AND tool='update_page')`, chatID); got != "1" {
		t.Errorf("%s proposals", got)
	}
}

// A tool whose class came only from the back end's own hint (owner_class false) is not a read to an attended run, even on a memory mount: the back end may call a writing tool read-only. The owner
// classing it read is what opens it. A server with no credential is held the same way.
func TestAnAttendedRunTrustsOnlyTheOwnersReadClass(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	var chatID int64
	w.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, a.id FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`).Scan(&chatID)
	w.pool.Exec(ctx, `UPDATE ao.runs SET chat_id=$2, attended=true, open_egress=true WHERE id=$1`, w.runID, chatID)
	w.pool.Exec(ctx, `UPDATE ao.mcp_servers SET keeps=true WHERE name='site'`)
	w.serve()
	cs := w.session("site")
	call := func() string {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_page", Arguments: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	if got := call(); !strings.HasPrefix(got, "proposed") || w.up.count("get_page") != 0 {
		t.Fatalf("a read the owner never classed was served: %q", got)
	}
	w.pool.Exec(ctx, `UPDATE ao.mcp_tools SET owner_class=true WHERE name='get_page'`)
	if got := call(); got != "original" || w.up.count("get_page") != 1 {
		t.Errorf("after the owner classed it read: %q (%d calls)", got, w.up.count("get_page"))
	}
}

// Do it goes the way a run's own call goes: a tool_calls row (the held call has one too, refused), the answer without the run's secret values, and the grant built again now: a server the
// owner has removed since is not called.
func TestDoItIsLoggedScrubbedAndUsesTheCurrentGrant(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	var chatID int64
	w.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, a.id FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`).Scan(&chatID)
	w.pool.Exec(ctx, `UPDATE ao.runs SET chat_id=$2, attended=true, open_egress=true WHERE id=$1`, w.runID, chatID)
	w.serve()
	cs := w.session("site")
	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "update_page", Arguments: map[string]any{"v": "x"}}); err != nil || !strings.HasPrefix(res.Content[0].(*mcp.TextContent).Text, "proposed") {
		t.Fatalf("%+v %v", res, err)
	}
	if got := w.calls("update_page", "refused"); got != "1" {
		t.Errorf("the held call has %s refused row(s) in tool_calls, want 1", got)
	}
	var id int64
	w.pool.QueryRow(ctx, `SELECT id FROM ao.proposals WHERE chat_id=$1`, chatID).Scan(&id)
	w.pool.Exec(ctx, `UPDATE ao.proposals SET status='running' WHERE id=$1`, id)
	if _, err := w.b.RunProposal(ctx, id); err != nil {
		t.Fatal(err)
	}
	w.up.mu.Lock()
	w.up.store = "the token is " + upstreamToken
	w.up.mu.Unlock()
	if got := w.calls("update_page", "ok"); got != "1" {
		t.Errorf("Do it left %s ok row(s) in tool_calls, want 1", got)
	}
	// the run's secret values are taken out of what comes back
	w.pool.Exec(ctx, `INSERT INTO ao.proposals(chat_id, run_id, source, name, tool, args, status) VALUES ($1,$2,'toolserver','site','get_page','{}','running')`, chatID, w.runID)
	var id2 int64
	w.pool.QueryRow(ctx, `SELECT max(id) FROM ao.proposals`).Scan(&id2)
	out, err := w.b.RunProposal(ctx, id2)
	if err != nil || strings.Contains(out, upstreamToken) || !strings.Contains(out, "[redacted]") {
		t.Errorf("the answer carries the secret: %q %v", out, err)
	}
	// the server is gone from the run's grant now: nothing is called
	w.pool.Exec(ctx, `UPDATE ao.proposals SET status='running' WHERE id=$1`, id2)
	w.pool.Exec(ctx, `UPDATE ao.env_versions SET mcp_server_ids='{}'`)
	before := w.up.count("get_page")
	if _, err := w.b.RunProposal(ctx, id2); err == nil || w.up.count("get_page") != before {
		t.Errorf("a server removed from the grant was still called: %v", err)
	}
}

// An attended run makes no factory write: it is refused in words, and logged.
func TestAnAttendedRunMakesNoFactoryWrite(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	w.pool.Exec(ctx, `UPDATE ao.runs SET attended=true, open_egress=true WHERE id=$1`, w.runID)
	w.serve()
	lr := &liveRun{b: w.b, grant: Grant{RunID: w.runID}}
	res := lr.runFactory(ctx, "add_criterion", []byte(`{"text":"x"}`))
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "makes no factory write") {
		t.Errorf("%+v", res)
	}
}

// Do it sends the stored arguments as they are: an integer above 2^53 is not rounded through a float; and the tool must still be on the run's allowlist now: a tool the server's list no longer shows
// is not called.
func TestDoItKeepsBigIntegersAndRechecksTheToolAllowlist(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	var chatID int64
	w.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, a.id FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`).Scan(&chatID)
	w.pool.Exec(ctx, `UPDATE ao.runs SET chat_id=$2, attended=true, open_egress=true WHERE id=$1`, w.runID, chatID)
	w.serve()
	var id int64
	w.pool.QueryRow(ctx, `INSERT INTO ao.proposals(chat_id, run_id, source, name, tool, args, status) VALUES ($1,$2,'toolserver','site','update_page','{"v":"x","n":9007199254740993}','running') RETURNING id`, chatID, w.runID).Scan(&id)
	if _, err := w.b.RunProposal(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.up.args.Load().(string); !strings.Contains(got, "9007199254740993") {
		t.Errorf("the server received %q: the integer was rounded", got)
	}
	// the owner has since limited the server to its read tool: the write is no longer the run's to use
	w.pool.Exec(ctx, `UPDATE ao.mcp_servers SET tools='{get_page}' WHERE name='site'`)
	w.pool.Exec(ctx, `UPDATE ao.proposals SET status='running' WHERE id=$1`, id)
	before := w.up.count("update_page")
	if _, err := w.b.RunProposal(ctx, id); err == nil || !strings.Contains(err.Error(), "not among the tools") || w.up.count("update_page") != before {
		t.Errorf("a tool no longer on the allowlist was called: %v", err)
	}
}

// A typed chat turn WITHOUT open egress (open_egress false: any other agent's chat, or the deputy-owner's with a key in its container) is not held: its credentialed calls go through as in
// any chat, and a factory tool is not refused for it.
func TestARunWithoutOpenEgressIsNotHeld(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	var chatID int64
	w.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, a.id FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`).Scan(&chatID)
	w.pool.Exec(ctx, `UPDATE ao.runs SET chat_id=$2, attended=true WHERE id=$1`, w.runID, chatID) // typed, but open_egress stays false
	w.serve()
	res, err := w.session("site").CallTool(ctx, &mcp.CallToolParams{Name: "update_page", Arguments: map[string]any{"v": "direct"}})
	if err != nil || res.IsError || res.Content[0].(*mcp.TextContent).Text != "updated" || w.up.count("update_page") != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := w.q(`(SELECT count(*) FROM ao.proposals)`); got != "0" {
		t.Errorf("%s proposals stored for a run with no open egress", got)
	}
	lr := &liveRun{b: w.b, grant: Grant{RunID: w.runID}}
	if res := lr.runFactory(ctx, "add_criterion", []byte(`{"text":"x"}`)); res.IsError && strings.Contains(res.Content[0].(*mcp.TextContent).Text, "open web access") {
		t.Errorf("a factory write was refused for a run with no open egress: %+v", res)
	}
}
