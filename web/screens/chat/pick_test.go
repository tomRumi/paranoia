package chat

import (
	"context"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pkgchat "agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
)

// The line under an agent on the Chat page is the plain words of the newest message; HTML in a message stays text.
func TestTheChatPageShowsTheNewestMessageInPlainWords(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hd := t.TempDir()
	os.WriteFile(filepath.Join(hd, "run"), []byte("#!/bin/sh\n"), 0o755)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: hd, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	hash, _ := core.HashPassword("a long enough password")
	owner := dbtest.User(t, ctx, pool, "boss", "owner", hash)
	for agent, body := range map[string]string{
		"engineer":  "Each reply starts a new **run**, but not a new **conversation**.",
		"architect": "<img src=x onerror=alert(1)> and [a link](/card/PAR-1)",
		"reviewer":  "# Long\n\n" + strings.Repeat("words ", 600),
	} {
		if _, err := pool.Exec(ctx, `WITH c AS (INSERT INTO ao.chats(agent_id, created_by) SELECT id, $1 FROM ao.agents WHERE name=$2 RETURNING id)
			INSERT INTO ao.messages(chat_id, role, body, created_by) SELECT id, 'user', $3, $1 FROM c`, owner, agent, body); err != nil {
			t.Fatal(err)
		}
	}
	srv := core.New(pool, 1)
	Register(core.Env{Core: srv, DB: pool}, Deps{Chats: &pkgchat.Chats{R: &pkgchat.Runner{DB: pool}}, Checks: &deputy.Checks{DB: pool}})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	resp, err := login(t, ts.URL, "boss").Get(ts.URL + "/chat")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(b)
	for _, want := range []string{
		">Each reply starts a new run, but not a new conversation.</div>",
		">&lt;img src=x onerror=alert(1)&gt; and a link</div>",
		">Long words words ", "words…</div>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
}
