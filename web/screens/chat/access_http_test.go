package chat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	pkgchat "agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
)

// Allow, Refuse, Take back and the click after research are the owner's alone, from this app (PAR-110 A2): a request without the owner's login, a member's and one with no origin
// change nothing.
func TestOnlyTheOwnerDecidesASessionsAccess(t *testing.T) {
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
	dbtest.User(t, ctx, pool, "helper", "member", hash)
	var chatID, req int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by, project_id) SELECT a.id, $1, p.id FROM ao.agents a, ao.projects p WHERE a.name='deputy-owner' AND p.slug='demo' RETURNING id`, owner).Scan(&chatID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `WITH s AS (INSERT INTO ao.mcp_servers(name, transport, url, ro_strategy) VALUES ('shop','http','https://shop.example.com/mcp','gateway_allowlist') RETURNING id)
		INSERT INTO ao.session_access(chat_id, server_id, reason) SELECT $1, id, 'look' FROM s RETURNING id`, chatID).Scan(&req); err != nil {
		t.Fatal(err)
	}
	srv := core.New(pool, 1)
	Register(core.Env{Core: srv, DB: pool}, Deps{Chats: &pkgchat.Chats{R: &pkgchat.Runner{DB: pool, Instance: "t-chat"}}, Checks: &deputy.Checks{DB: pool}})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	base := ts.URL
	ownerC, memberC := login(t, base, "boss"), login(t, base, "helper")
	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	thread := "/chat/deputy-owner/" + strconv.FormatInt(chatID, 10)
	one := thread + "/access/" + strconv.FormatInt(req, 10)
	state := func() (s string) {
		pool.QueryRow(ctx, `SELECT state||' '||confirmed_research FROM ao.session_access WHERE id=$1`, req).Scan(&s)
		return s
	}
	for _, path := range []string{one + "/allow", one + "/refuse", one + "/take-back", thread + "/access-confirm"} {
		for who, c := range map[string]*http.Client{"nobody": anon, "a member": memberC} {
			if code, _ := send(t, c, base, path, base); code == 200 || state() != "requested 0" {
				t.Errorf("%s posting %s: %d, the request is %q", who, path, code, state())
			}
		}
		if code, _ := send(t, ownerC, base, path, ""); code == 200 || state() != "requested 0" {
			t.Errorf("no origin posting %s: %d, the request is %q", path, code, state())
		}
	}
	if code, _ := send(t, ownerC, base, one+"/refuse", base); code != 200 || state() != "refused 0" {
		t.Errorf("the owner's Refuse: %d, the request is %q", code, state())
	}
}
