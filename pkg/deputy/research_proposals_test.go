package deputy_test

import (
	"context"
	"encoding/json"
	"testing"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/deputy"
)

// Slice 10C: a research-marked run with no open egress (the deputy-owner on Max stays walled) proposes on the same path as an attended one, and CallerOf reports the mark; a run that is
// neither still has nothing to propose.
func TestAResearchMarkedRunProposes(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	owner := f.owner()
	var chatID int64
	if err := f.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, $1 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, owner).Scan(&chatID); err != nil {
		t.Fatal(err)
	}
	run, _, err := f.checks.R.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:r:1", Agent: "deputy-owner", Mode: "rw", Workspace: "chat-r", ChatID: chatID, Message: "x"})
	if err != nil {
		t.Fatal(err)
	}
	ps := &deputy.Proposals{DB: f.pool}
	if _, err := ps.Propose(ctx, run, deputy.SourceDeputy, "act", "", json.RawMessage(`{"action":"projects_create"}`)); err == nil {
		t.Fatal("a run neither open nor marked proposed")
	}
	f.pool.Exec(ctx, `UPDATE ao.runs SET research_marked=true WHERE id=$1`, run)
	by, err := deputy.CallerOf(ctx, f.pool, run)
	if err != nil || !by.ResearchMarked || by.OpenEgress {
		t.Fatalf("%+v %v", by, err)
	}
	if _, err := ps.Propose(ctx, run, deputy.SourceDeputy, "act", "", json.RawMessage(`{"action":"projects_create"}`)); err != nil {
		t.Fatal(err)
	}
	if pend, err := ps.Pending(ctx, chatID); err != nil || len(pend) != 1 {
		t.Fatalf("pending %d %v", len(pend), err)
	}
}
