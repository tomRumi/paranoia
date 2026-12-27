package chat_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/render"
)

const diskHit = `{"disk":true,"disk_bytes":3221225472,"disk_folder":"/work"}`

// filler is a launcher whose first run is ended by the disk guard: the reason is on the run when the container is seen gone.
type filler struct {
	*fake
	hit func(name string)
}

func (f *filler) Inspect(ctx context.Context, name string) (contract.ContainerState, error) {
	if f.hit != nil {
		f.hit(name)
		f.hit = nil
	}
	return f.fake.Inspect(ctx, name)
}

// PAR-30: a turn the disk guard ended is failed with that reason although it left an answer and ended with 0, its next turn is told, and a left-over one is not "lost".
func TestATurnThatFilledTheDiskIsFailedAndTheNextOneIsTold(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	mark := func(name string) {
		if _, err := pool.Exec(ctx, `UPDATE ao.runs SET limit_hit=$2::jsonb WHERE container_name=$1`, name, diskHit); err != nil {
			t.Error(err)
		}
	}
	f := &filler{fake: &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "done"}, hit: mark}
	r := &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}
	cs := &chat.Chats{R: r}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	id, err := cs.Open(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"one", "two"} {
		if _, _, err := cs.Send(ctx, id, owner, m, m); err != nil {
			t.Fatal(err)
		}
		waited(t, cs)
	}
	var status, reason string
	pool.QueryRow(ctx, `SELECT status, coalesce(reason,'') FROM ao.runs WHERE chat_id=$1 ORDER BY id LIMIT 1`, id).Scan(&status, &reason)
	if status != "failed" || !strings.HasPrefix(reason, "This run filled the disk: it wrote 3.0 GB, most of it in /work.") {
		t.Fatalf("the run ended %q: %q", status, reason)
	}
	if len(f.msgs) != 2 || !strings.Contains(f.msgs[1], "From Paranoia, about your last run in this session: This run filled the disk") || strings.Contains(f.msgs[1], "Do not start that command") {
		t.Errorf("the next turn was told %q", f.msgs)
	}

	if _, _, err := r.Insert(ctx, chat.Turn{Kind: "chat", RunKey: "chat:9:left", Agent: "deputy-owner", Mode: "rw"}); err != nil {
		t.Fatal(err)
	}
	mark("chat-9-left")
	if _, err := r.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	pool.QueryRow(ctx, `SELECT status, coalesce(reason,'') FROM ao.runs WHERE run_key='chat:9:left'`).Scan(&status, &reason)
	if status != "failed" || !strings.HasPrefix(reason, "This run filled the disk") {
		t.Errorf("the left-over run ended %q: %q", status, reason)
	}
}
