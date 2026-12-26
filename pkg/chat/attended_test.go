package chat_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/render"
)

// attended is true for exactly the chat turn a person typed: a scheduled firing's run (its chat has a schedule) is not, and the owner's later decision lines are what the next typed turn is
// told first, once.
func TestOnlyATypedChatTurnIsAttendedAndItsNextTurnReadsTheOwnersDecisions(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "ok"}
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
	var system int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&system)

	typed, err := cs.New(ctx, "deputy-owner", system)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cs.Send(ctx, typed, system, "k1", "Look it up."); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	var sched, fired int64
	pool.QueryRow(ctx, `INSERT INTO ao.schedules(name, prompt, spec, next_run_at, created_by) VALUES ('Weekly','Check.','daily at 06:00', now(), $1) RETURNING id`, system).Scan(&sched)
	pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, title, created_by, schedule_id) SELECT id, 'Weekly', $1, $2 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, system, sched).Scan(&fired)
	if res, err := cs.Fire(ctx, fired, system, "schedule:1:1", "Check."); err != nil || res.Status != "ok" {
		t.Fatalf("%+v %v", res, err)
	}
	// nor is the run that decides memory notes (PAR-178), which no person typed
	var decides int64
	pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, title, created_by, decides_notes, notes_of) SELECT id, 'Memory notes', $1, true, $2 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, system, typed).Scan(&decides)
	if res, err := cs.Fire(ctx, decides, system, "memory-notes:1", "Decide."); err != nil || res.Status != "ok" {
		t.Fatalf("%+v %v", res, err)
	}
	for chatID, want := range map[int64]bool{typed: true, fired: false, decides: false} {
		var got bool
		if err := pool.QueryRow(ctx, `SELECT attended FROM ao.runs WHERE chat_id=$1`, chatID).Scan(&got); err != nil || got != want {
			t.Errorf("chat %d: attended %v (%v), want %v", chatID, got, err, want)
		}
	}
	var checks int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.runs WHERE attended AND kind<>'chat'`).Scan(&checks)
	if checks != 0 {
		t.Errorf("%d runs of another kind are attended", checks)
	}

	// the owner decided a held write: a system line with no user message to end; the next turn is told it, once
	pool.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, created_by) SELECT id, 'system', 'The owner confirmed: act {}. Done. Result: created', agent_id FROM ao.chats WHERE id=$1`, typed)
	if _, _, err := cs.Send(ctx, typed, system, "k2", "Thanks."); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	if _, _, err := cs.Send(ctx, typed, system, "k3", "And now?"); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	told := f.msgs
	if len(told) < 4 || !strings.Contains(told[len(told)-2], "The owner confirmed: act {}. Done. Result: created") || !strings.HasSuffix(told[len(told)-2], "Thanks.") {
		t.Errorf("the turn after the decision was told %q", told)
	}
	if strings.Contains(told[len(told)-1], "The owner confirmed") || told[len(told)-1] != "And now?" {
		t.Errorf("the decision was told again: %q", told[len(told)-1])
	}
}
