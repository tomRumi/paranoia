package chat_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/render"
)

// A chat turn of a "Latest Opus" agent takes the newest Opus switched on; a name the provider does not know is said in words; with no Opus on nothing starts and the reason is said.
func TestAChatTurnOfALatestAgent(t *testing.T) {
	ctx := context.Background()
	pool := site(t)
	exec := func(q string) {
		t.Helper()
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE ao.agent_versions SET model_family='opus' WHERE id IN (SELECT current_version_id FROM ao.agents WHERE name='deputy-owner')`)
	exec(`INSERT INTO ao.provider_models(provider_id,model) SELECT id,'claude-opus-5-6' FROM ao.providers WHERE name='anthropic-max'`)
	f := &fake{runDir: t.TempDir(), rd: &render.Renderer{Pool: pool}, answer: "no such model", exit: 13, report: `{"stop_reason":"model_not_found"}`}
	cs := &chat.Chats{R: &chat.Runner{DB: pool, L: f, RunDir: f.runDir, Instance: "t-chat", Poll: 10 * time.Millisecond}}
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system'`).Scan(&owner)
	id, err := cs.Open(ctx, "deputy-owner", owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cs.Send(ctx, id, owner, "k1", "hi"); err != nil {
		t.Fatal(err)
	}
	cs.Wait()
	var model, reason string
	pool.QueryRow(ctx, `SELECT model, coalesce(reason,'') FROM ao.runs WHERE chat_id=$1`, id).Scan(&model, &reason)
	if model != "claude-opus-5-6" || !strings.Contains(reason, "Provider anthropic-max does not know the model claude-opus-5-6") || !strings.Contains(reason, "Models page") {
		t.Fatalf("model %q, reason %q", model, reason)
	}
	var line string
	pool.QueryRow(ctx, `SELECT body FROM ao.messages WHERE chat_id=$1 AND role='system' ORDER BY id DESC LIMIT 1`, id).Scan(&line)
	if !strings.HasPrefix(line, "The turn ended failed: Provider anthropic-max") || strings.Contains(line, "..") {
		t.Fatalf("thread line %q", line)
	}
	exec(`UPDATE ao.provider_models SET enabled=false WHERE model LIKE 'claude-opus-%'`)
	_, _, err = cs.Send(ctx, id, owner, "k2", "again")
	cs.Wait()
	var runs int
	var said string
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.runs WHERE chat_id=$1`, id).Scan(&runs)
	pool.QueryRow(ctx, `SELECT coalesce(string_agg(body,' '),'') FROM ao.messages WHERE chat_id=$1`, id).Scan(&said)
	if err != nil {
		said += " " + err.Error()
	}
	if runs != 1 || !strings.Contains(said, "No Opus model is switched on for provider anthropic-max") {
		t.Fatalf("runs %d, said %q", runs, said)
	}
}
