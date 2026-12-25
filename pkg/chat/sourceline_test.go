package chat_test

import (
	"context"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
)

type noSource struct{ *fake }

const noSourceLine = chat.SourceLine + " the project p named as the source does not hold the running version abc."

func (n noSource) Prepare(ctx context.Context, sp contract.WakeSpec) (contract.WakeSpec, error) {
	sp, err := n.fake.Prepare(ctx, sp)
	sp.Notice = noSourceLine
	return sp, err
}

// The line about a missing source is written once per run, does not end the owner's message (the answer does), and the next turn is not told it was the owner's decision.
func TestTheNoSourceLineIsSaidOncePerRunBesideTheAnswer(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "Here."}
	r := &chat.Runner{DB: pool, L: noSource{f}, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}
	cs := &chat.Chats{R: r}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	id, err := cs.Open(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cs.Send(ctx, id, owner, "k1", "Hello"); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	ms, err := cs.Messages(ctx, id)
	if err != nil || len(ms) != 3 || ms[1].Role != "system" || ms[1].Body != noSourceLine || ms[1].RunID == 0 || ms[2].Role != "agent" || ms[2].Body != "Here." || ms[0].Pending {
		t.Fatalf("want message, notice, answer: %+v %v", ms, err)
	}
	r.Run(ctx, ms[1].RunID, chat.Turn{Kind: "chat", RunKey: "chat:again", Agent: "deputy-owner", Mode: "rw"}) // Prepare again
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.messages WHERE run_id=$1 AND role='system' AND reply_to IS NULL`, ms[1].RunID).Scan(&n)
	if n != 1 {
		t.Fatalf("the notice is there %d times, want once", n)
	}
	if _, _, err := cs.Send(ctx, id, owner, "k2", "Again"); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	if got := f.msgs[len(f.msgs)-1]; got != "Again" {
		t.Fatalf("the next turn was told %q, want the owner's words alone", got)
	}
}
