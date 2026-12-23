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

// hung is a launcher whose podman never answers the named calls: they return when their context ends, as launcher.Step.Pod does when it kills the command.
type hung struct {
	*fake
	start, look bool
}

func (h hung) Start(ctx context.Context, sp contract.WakeSpec) error {
	if h.start {
		<-ctx.Done()
		return ctx.Err()
	}
	return h.fake.Start(ctx, sp)
}

func (h hung) Inspect(ctx context.Context, name string) (contract.ContainerState, error) {
	if h.look {
		<-ctx.Done()
		return contract.ContainerState{}, ctx.Err()
	}
	return h.fake.Inspect(ctx, name)
}

func (h hung) Remove(ctx context.Context, name string) error { <-ctx.Done(); return ctx.Err() }

func TestATurnEndsWhilePodmanHangs(t *testing.T) {
	for name, c := range map[string]struct {
		start, look  bool
		status, says string
	}{
		"start": {true, false, "failed", "the run could not start: podman does not answer"},
		"look":  {false, true, "timeout", "podman does not answer"},
	} {
		t.Run(name, func(t *testing.T) {
			defer chat.ShortBounds(500 * time.Millisecond)()
			ctx := context.Background()
			pool := site(t)
			f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "x"}
			cs := &chat.Chats{R: &chat.Runner{DB: pool, L: hung{f, c.start, c.look}, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond, Unit: 10 * time.Millisecond}}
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
			if status != c.status || !strings.Contains(reason, c.says) {
				t.Fatalf("the run ended %q: %q", status, reason)
			}
		})
	}
}
