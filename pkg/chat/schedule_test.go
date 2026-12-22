package chat_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/store/dbtest"
)

// A fired turn is the chat's own turn run to its end: the result is read from the thread (the answer, with its run), a second fire of the same key starts nothing, and a chat made for a
// schedule (schedule_id) is listed for every owner and never the one Open returns.
func TestAFiredTurnEndsWithItsResultAndAScheduleChatIsListedNotOpened(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "Images and harnesses are current."}
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
	var system, sched, chatID int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&system)
	other := dbtest.User(t, ctx, pool, "second-owner", "owner", "x")
	if err := pool.QueryRow(ctx, `INSERT INTO ao.schedules(name, prompt, spec, next_run_at, created_by) VALUES ('Weekly updates','Check.','daily at 06:00', now(), $1) RETURNING id`, system).Scan(&sched); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, title, created_by, schedule_id) SELECT id, 'Weekly updates', $1, $2 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, system, sched).Scan(&chatID); err != nil {
		t.Fatal(err)
	}
	res, err := cs.Fire(ctx, chatID, system, "schedule:1:100", "Check for updates.")
	if err != nil || res.Status != "ok" || res.Note != "Images and harnesses are current." || res.RunID == 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := cs.Fire(ctx, chatID, system, "schedule:1:100", "Check for updates."); !errors.Is(err, chat.ErrFired) {
		t.Errorf("the same moment fired twice: %v", err)
	}
	var runs int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.runs WHERE chat_id=$1`, chatID).Scan(&runs)
	if runs != 1 || len(f.msgs) != 1 || f.msgs[0] != "Check for updates." {
		t.Errorf("%d runs, the agent was told %q", runs, f.msgs)
	}
	var origin int64 // the origin of a run is readable at run time: runs.chat_id -> chats.schedule_id
	pool.QueryRow(ctx, `SELECT c.schedule_id FROM ao.runs r JOIN ao.chats c ON c.id=r.chat_id WHERE r.id=$1`, res.RunID).Scan(&origin)
	if origin != sched {
		t.Errorf("the run's chat has schedule %d, want %d", origin, sched)
	}
	ss, err := cs.Sessions(ctx, "deputy-owner", other, "owner")
	if err != nil || len(ss) != 1 || ss[0].ID != chatID || ss[0].Label != "Weekly updates" {
		t.Errorf("another owner's sessions: %+v %v", ss, err)
	}
	if err := cs.Owns(ctx, chatID, "deputy-owner", other, "owner"); err != nil {
		t.Errorf("another owner may not open the schedule's chat: %v", err)
	}
	// a schedule's chat is the owner role's: a login of another role neither lists nor opens it
	member := dbtest.User(t, ctx, pool, "a-member", "member", "x")
	for _, role := range []string{"", "member", "admin", "viewer"} {
		if ss, err := cs.Sessions(ctx, "deputy-owner", member, role); err != nil || len(ss) != 0 {
			t.Errorf("role %q lists the schedule's chat: %+v %v", role, ss, err)
		}
		if err := cs.Owns(ctx, chatID, "deputy-owner", member, role); !errors.Is(err, chat.ErrNotYours) {
			t.Errorf("role %q opens the schedule's chat: %v", role, err)
		}
	}
	if id, err := cs.Open(ctx, "deputy-owner", system); err != nil || id == chatID {
		t.Errorf("Open returned the schedule's chat %d (%v): a person's newest chat is one they started", id, err)
	}
}

// A turn that cannot start is a failure with its words, from the thread, not a hang or an error of Fire.
func TestAFiredTurnThatCannotStartIsAFailureInWords(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}}
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat"}}
	var system, chatID int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&system)
	chatID, err := cs.New(ctx, "deputy-owner", system)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.agents SET current_version_id=NULL WHERE name='deputy-owner'`); err != nil {
		t.Fatal(err)
	}
	res, err := cs.Fire(ctx, chatID, system, "k", "Go.")
	if err != nil || res.Status != "failed" || !strings.Contains(res.Note, "could not start") {
		t.Fatalf("%+v %v", res, err)
	}
}
