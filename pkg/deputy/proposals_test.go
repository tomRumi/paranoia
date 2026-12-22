package deputy_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/deputy"
)

// held writes of an attended chat run: stored, listed, done once by Do it (outside the run, by Exec) with the owner named in the history and the result in the thread, dropped on Drop
// with nothing done; a second decision of the same proposal finds it decided; a run without open egress has nothing to propose; CallerOf reports the run as attended.
func TestAnAttendedRunsProposalIsDecidedOnceByTheOwner(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	pool := f.pool
	owner := f.owner()
	var chatID int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, $1 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, owner).Scan(&chatID); err != nil {
		t.Fatal(err)
	}
	run, _, err := f.checks.R.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:p:1", Agent: "deputy-owner", Mode: "rw", Workspace: "chat-p", ChatID: chatID, Message: "x"})
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET open_egress=true WHERE id=$1`, run) // the walls decided: this run's list is open
	by, err := deputy.CallerOf(ctx, pool, run)
	if err != nil || !by.OpenEgress {
		t.Fatalf("%+v %v", by, err)
	}
	var execs []string
	ps := &deputy.Proposals{DB: pool, Exec: func(_ context.Context, p deputy.Proposal) (string, error) {
		execs = append(execs, p.Name)
		if p.Name == "ack_alert" {
			return "", errors.New("no such alert")
		}
		return "created it", nil
	}}
	id1, err := ps.Propose(ctx, run, deputy.SourceDeputy, "act", "", json.RawMessage(`{"action":"projects_create"}`))
	if err != nil {
		t.Fatal(err)
	}
	id2, _ := ps.Propose(ctx, run, deputy.SourceDeputy, "comment_on_card", "", json.RawMessage(`{"card":"X-1","text":"t"}`))
	id3, _ := ps.Propose(ctx, run, deputy.SourceDeputy, "ack_alert", "", json.RawMessage(`{"id":9}`))
	if pend, err := ps.Pending(ctx, chatID); err != nil || len(pend) != 3 || len(execs) != 0 {
		t.Fatalf("pending %d (%v), ran %v: a proposal ran before the owner clicked", len(pend), err, execs)
	}
	if out, err := ps.DoIt(ctx, id1, chatID, owner); err != nil || out != "created it" {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := ps.DoIt(ctx, id1, chatID, owner); err == nil || !strings.Contains(err.Error(), "already decided") {
		t.Errorf("a second Do it: %v", err)
	}
	if err := ps.Drop(ctx, id2, chatID, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.DoIt(ctx, id3, chatID, owner); err == nil {
		t.Errorf("the failure of the action was not returned")
	}
	if len(execs) != 2 || execs[0] != "act" || execs[1] != "ack_alert" {
		t.Errorf("executed %v: Drop must run nothing, Do it exactly once", execs)
	}
	var who, summary string
	pool.QueryRow(ctx, `SELECT a.name, h.summary FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.action='proposal.confirmed' ORDER BY h.id LIMIT 1`).Scan(&who, &summary)
	var ownerName string
	pool.QueryRow(ctx, `SELECT name FROM ao.actors WHERE id=$1`, owner).Scan(&ownerName)
	if who != ownerName || !strings.Contains(summary, "act") || !strings.Contains(summary, "as the deputy-owner") {
		t.Errorf("history: actor %q (owner %q), %q", who, ownerName, summary)
	}
	var dropped int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='proposal.dropped' AND actor_id=$1`, owner).Scan(&dropped)
	if dropped != 1 {
		t.Errorf("%d drops recorded", dropped)
	}
	var lines []string
	rows, _ := pool.Query(ctx, `SELECT body FROM ao.messages WHERE chat_id=$1 AND role='system' AND reply_to IS NULL ORDER BY id`, chatID)
	for rows.Next() {
		var b string
		rows.Scan(&b)
		lines = append(lines, b)
	}
	rows.Close()
	if len(lines) != 3 || !strings.Contains(lines[0], "Done. Result: created it") || !strings.Contains(lines[1], "dropped") || !strings.Contains(lines[2], "did not happen: no such alert") {
		t.Errorf("thread lines: %q", lines)
	}
	// a run without open egress has nothing to propose
	plain, _, _ := f.checks.R.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:p:2", Agent: "deputy-owner", Mode: "rw", Workspace: "chat-p", Message: "x"})
	if _, err := ps.Propose(ctx, plain, deputy.SourceDeputy, "act", "", nil); err == nil {
		t.Errorf("a proposal was stored for a run that is without open egress")
	}
}

// A start_check proposed from an attended chat is held (no check is queued), and after Do it the tool's own code queues the check for the card, as when the owner asked: the held write is
// the real one, run later outside the run.
func TestAHeldStartCheckQueuesTheCheckAfterDoIt(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	owner := f.owner()
	var chatID int64
	f.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, $1 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, owner).Scan(&chatID)
	run, _, err := f.checks.R.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:sc:1", Agent: "deputy-owner", Mode: "rw", Workspace: "chat-sc", ChatID: chatID, Message: "x"})
	if err != nil {
		t.Fatal(err)
	}
	f.pool.Exec(ctx, `UPDATE ao.runs SET open_egress=true WHERE id=$1`, run)
	ps := &deputy.Proposals{DB: f.pool, Exec: f.tools.Execute}
	f.tools.Hold = ps.Propose
	args := `{"card":"` + f.key() + `"}`
	out, err := f.tools.Call(ctx, run, "start_check", args)
	if err != nil || out != deputy.HeldWords {
		t.Fatalf("%q %v", out, err)
	}
	var queued int
	f.pool.QueryRow(ctx, `SELECT count(*) FROM ao.deputy_checks`).Scan(&queued)
	if queued != 0 {
		t.Fatalf("%d checks queued before the owner clicked", queued)
	}
	pend, _ := ps.Pending(ctx, chatID)
	if len(pend) != 1 {
		t.Fatalf("%d pending", len(pend))
	}
	res, err := ps.DoIt(ctx, pend[0].ID, chatID, owner)
	if err != nil || !strings.Contains(res, "Queued a check run of "+f.key()) {
		t.Fatalf("%q %v", res, err)
	}
	f.pool.QueryRow(ctx, `SELECT count(*) FROM ao.deputy_checks`).Scan(&queued)
	if queued != 1 {
		t.Errorf("%d checks queued after Do it, want 1", queued)
	}
	if _, err := ps.DoIt(ctx, pend[0].ID, chatID, owner); err == nil {
		t.Errorf("a second Do it ran")
	}
}

// A proposal a crash left running is marked failed at the next start, with a line in the thread saying it may or may not have happened; a pending one is left alone.
func TestAProposalLeftRunningByACrashIsMarkedFailedAtStart(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	owner := f.owner()
	var chatID int64
	f.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, $1 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, owner).Scan(&chatID)
	run, _, _ := f.checks.R.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:rc:1", Agent: "deputy-owner", Mode: "rw", Workspace: "chat-rc", ChatID: chatID, Message: "x"})
	f.pool.Exec(ctx, `UPDATE ao.runs SET open_egress=true WHERE id=$1`, run)
	ps := &deputy.Proposals{DB: f.pool}
	a, _ := ps.Propose(ctx, run, deputy.SourceDeputy, "act", "", json.RawMessage(`{"action":"x"}`))
	b, _ := ps.Propose(ctx, run, deputy.SourceDeputy, "ack_alert", "", json.RawMessage(`{"id":1}`))
	f.pool.Exec(ctx, `UPDATE ao.proposals SET status='running' WHERE id=$1`, a)
	if n, err := ps.Recover(ctx); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	var sa, sb, line string
	f.pool.QueryRow(ctx, `SELECT status FROM ao.proposals WHERE id=$1`, a).Scan(&sa)
	f.pool.QueryRow(ctx, `SELECT status FROM ao.proposals WHERE id=$1`, b).Scan(&sb)
	f.pool.QueryRow(ctx, `SELECT body FROM ao.messages WHERE chat_id=$1 AND role='system'`, chatID).Scan(&line)
	if sa != "failed" || sb != "pending" || !strings.Contains(line, "may or may not have happened") {
		t.Errorf("%s %s %q", sa, sb, line)
	}
}

// A closed tab cancels the request that carried Do it: the doing and its record still finish on a context of their own, so the proposal ends done and the thread says so.
func TestDoItFinishesWhenTheRequestIsCancelled(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	owner := f.owner()
	var chatID int64
	f.pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, $1 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, owner).Scan(&chatID)
	run, _, _ := f.checks.R.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:cx:1", Agent: "deputy-owner", Mode: "rw", Workspace: "chat-cx", ChatID: chatID, Message: "x"})
	f.pool.Exec(ctx, `UPDATE ao.runs SET open_egress=true WHERE id=$1`, run)
	rctx, cancel := context.WithCancel(ctx)
	ps := &deputy.Proposals{DB: f.pool, Exec: func(c context.Context, p deputy.Proposal) (string, error) {
		cancel() // the tab closes while the action runs
		if err := c.Err(); err != nil {
			return "", err // the action itself must not be cut with the request
		}
		return "done anyway", nil
	}}
	id, _ := ps.Propose(ctx, run, deputy.SourceDeputy, "act", "", json.RawMessage(`{"action":"x"}`))
	if _, err := ps.DoIt(rctx, id, chatID, owner); err != nil {
		t.Fatal(err)
	}
	var st, line string
	f.pool.QueryRow(ctx, `SELECT status FROM ao.proposals WHERE id=$1`, id).Scan(&st)
	f.pool.QueryRow(ctx, `SELECT body FROM ao.messages WHERE chat_id=$1 AND role='system'`, chatID).Scan(&line)
	if st != "done" || !strings.Contains(line, "done anyway") {
		t.Errorf("status %q, thread %q", st, line)
	}
}
