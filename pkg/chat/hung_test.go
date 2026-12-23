package chat_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
)

// mute is a launcher whose podman stops answering while down is set: Inspect returns an error.
type mute struct {
	*fake
	down atomic.Bool
}

func (m *mute) Inspect(ctx context.Context, name string) (contract.ContainerState, error) {
	if m.down.Load() {
		return contract.ContainerState{}, errors.New("podman inspect: cannot connect to Podman")
	}
	return m.fake.Inspect(ctx, name)
}

// waited fails the test when the turns in flight do not end.
func waited(t *testing.T, cs *chat.Chats) {
	t.Helper()
	done := make(chan struct{})
	go func() { cs.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the turn never ended")
	}
}

func TestATurnEndsWhilePodmanGivesErrorsAndTheChatTakesTheNextMessage(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	m := &mute{fake: &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "ok then"}}
	m.down.Store(true)
	// a "minute" of 10 ms: the 30-minute no-progress rule ends the run after 300 ms
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: m, RunDir: m.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond, Unit: 10 * time.Millisecond}}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	id, err := cs.Open(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cs.Send(ctx, id, owner, "k1", "one"); err != nil {
		t.Fatal(err)
	}
	waited(t, cs)
	var status, reason string
	pool.QueryRow(ctx, `SELECT status, coalesce(reason,'') FROM ao.runs WHERE chat_id=$1`, id).Scan(&status, &reason)
	if status != "timeout" || !strings.Contains(reason, "podman does not answer") || !strings.Contains(reason, "no progress for 30 minutes") {
		t.Fatalf("the run ended %q: %q", status, reason)
	}
	m.down.Store(false)
	if _, _, err := cs.Send(ctx, id, owner, "k2", "two"); err != nil {
		t.Fatal(err)
	}
	waited(t, cs)
	ms, _ := cs.Messages(ctx, id)
	if last := ms[len(ms)-1]; last.Role != "agent" || last.Body != "ok then" {
		t.Fatalf("the next message was not answered: %+v", ms)
	}
}

func TestAResearchMarkThatCannotBeWrittenLeavesNoRun(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "x"}
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	id, err := cs.Open(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE FUNCTION ao.t_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'the mark is refused'; END $$`,
		`CREATE TRIGGER t_refuse BEFORE UPDATE OF research_marked ON ao.runs FOR EACH ROW EXECUTE FUNCTION ao.t_refuse()`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, research, created_by) VALUES ($1,'system','found','answer',$2)`, id, owner); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cs.Send(ctx, id, owner, "k1", "one"); err != nil {
		t.Fatal(err)
	}
	waited(t, cs)
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.runs WHERE chat_id=$1`, id).Scan(&n)
	if n != 0 {
		t.Fatalf("%d run rows are left that nobody runs", n)
	}
}
