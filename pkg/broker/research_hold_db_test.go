package broker

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Slice 10C: a research-marked run (no open egress: the deputy-owner on Max stays walled) has every call to a tool server that carries a credential held as a proposal, a read too,
// until the owner turns on "Tool servers with a login" after research (deputy_after_research_toolservers); a run that is not marked calls it as before.
func TestAResearchMarkedRunsCredentialedCallIsHeldUntilTheSwitch(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	var chatID int64
	if err := w.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, a.id FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`).Scan(&chatID); err != nil {
		t.Fatal(err)
	}
	w.pool.Exec(ctx, `UPDATE ao.runs SET chat_id=$2 WHERE id=$1`, w.runID, chatID)
	w.serve()
	cs := w.session("site")
	call := func(tool string) string {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"v": "from-the-web"}})
		if err != nil || res.IsError {
			t.Fatalf("%s: %+v %v", tool, res, err)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	if got := call("get_page"); got != "original" { // not marked: served
		t.Fatalf("an unmarked run's read: %q", got)
	}
	w.pool.Exec(ctx, `UPDATE ao.runs SET research_marked=true WHERE id=$1`, w.runID)
	for _, tool := range []string{"get_page", "update_page"} {
		if got := call(tool); !strings.HasPrefix(got, "proposed; waiting for the owner") {
			t.Fatalf("a marked run's %s was not held: %q", tool, got)
		}
	}
	if w.up.count("get_page") != 1 || w.up.count("update_page") != 0 || w.up.get() != "original" {
		t.Fatalf("a held call reached the back end: %v", w.up.calls)
	}
	if got := w.q(`(SELECT count(*) FROM ao.proposals WHERE chat_id=$1 AND source='toolserver' AND status='pending')`, chatID); got != "2" {
		t.Fatalf("%s pending proposals, want 2", got)
	}
	if got := w.q(`(SELECT string_agg(DISTINCT refusal,' ') FROM ao.tool_calls WHERE run_id=$1 AND status='refused')`, w.runID); !strings.Contains(got, "research") {
		t.Errorf("the held call's row does not say why: %q", got)
	}
	w.pool.Exec(ctx, `INSERT INTO ao.settings(key,value) VALUES ('deputy_after_research_toolservers','true')`)
	if got := call("update_page"); got != "updated" || w.up.get() != "from-the-web" {
		t.Fatalf("with the switch on the call was not made: %q", got)
	}
}

// The open-egress case is not weakened: the switch after research does not open a run with open egress, whose calls stay held by the attended rule.
func TestTheSwitchAfterResearchDoesNotOpenAnOpenEgressRun(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	var chatID int64
	w.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, a.id FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`).Scan(&chatID)
	w.pool.Exec(ctx, `UPDATE ao.runs SET chat_id=$2, attended=true, open_egress=true, research_marked=true WHERE id=$1`, w.runID, chatID)
	w.pool.Exec(ctx, `INSERT INTO ao.settings(key,value) VALUES ('deputy_after_research_toolservers','true')`)
	w.serve()
	res, err := w.session("site").CallTool(ctx, &mcp.CallToolParams{Name: "update_page", Arguments: map[string]any{"v": "x"}})
	if err != nil || !strings.HasPrefix(res.Content[0].(*mcp.TextContent).Text, "proposed") || w.up.count("update_page") != 0 {
		t.Fatalf("an open-egress run's call went out: %+v %v", res, err)
	}
}

// A memory mount (a server that keeps what it is sent, with a credential) in a research-marked run: the reads the owner classed read are served, its writes are held, so what the turn read
// in a research answer is never written into memory without the owner's click.
func TestAResearchMarkedRunReadsMemoryButItsWritesAreHeld(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	var chatID int64
	w.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, a.id FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`).Scan(&chatID)
	w.pool.Exec(ctx, `UPDATE ao.runs SET chat_id=$2, research_marked=true WHERE id=$1`, w.runID, chatID)
	w.pool.Exec(ctx, `UPDATE ao.mcp_servers SET keeps=true WHERE name='site'`)
	w.pool.Exec(ctx, `UPDATE ao.mcp_tools SET owner_class=true WHERE name='get_page'`)
	w.serve()
	cs := w.session("site")
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_page", Arguments: map[string]any{}})
	if err != nil || res.IsError || res.Content[0].(*mcp.TextContent).Text != "original" {
		t.Fatalf("the memory read was held or failed: %+v %v", res, err)
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "update_page", Arguments: map[string]any{"v": "poisoned"}})
	if err != nil || !strings.HasPrefix(res.Content[0].(*mcp.TextContent).Text, "proposed") || w.up.count("update_page") != 0 {
		t.Fatalf("the memory write was not held: %+v %v", res, err)
	}
}
