package chat

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	pkgchat "agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
)

// vols is a box that keeps scratch volumes in a map.
type vols map[string]bool

func (v vols) ScratchBytes(context.Context, string) (int64, error) { return 0, nil }
func (v vols) ScratchVolumes(context.Context) ([]string, error)    { return nil, nil }
func (v vols) RemoveScratchVolume(_ context.Context, n string) error {
	delete(v, n)
	return nil
}

// The thread of a chat that holds a research workspace shows End research to the owner; pressing it deletes the volume and the workspace's row, and the button is gone; a member is
// refused and nothing is deleted; a chat with no workspace shows no button.
func TestEndResearchIsTheOwnersButtonInTheThread(t *testing.T) {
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
	var chatID, bare int64
	pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, $1 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, owner).Scan(&chatID)
	pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, $1 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, owner).Scan(&bare)
	v := vols{"ao-scratch-t-chat1": true}
	pool.Exec(ctx, `INSERT INTO ao.research_scratch(chat_id, volume) VALUES ($1,'ao-scratch-t-chat1')`, chatID)
	r := &pkgchat.Runner{DB: pool, Instance: "t-chat"}
	srv := core.New(pool, 1)
	Register(core.Env{Core: srv, DB: pool}, Deps{Chats: &pkgchat.Chats{R: r}, Checks: &deputy.Checks{DB: pool}, Research: &pkgchat.Research{R: r, V: v}})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	base := ts.URL
	ownerC, memberC := login(t, base, "boss"), login(t, base, "helper")
	thread := "/chat/deputy-owner/" + strconv.FormatInt(chatID, 10)
	if code, _ := send(t, ownerC, base, thread+"/end-research", ""); code == 200 || !v["ao-scratch-t-chat1"] {
		t.Fatalf("a request with no origin: %d, the workspace was deleted: %v", code, !v["ao-scratch-t-chat1"])
	}
	if code, _ := send(t, memberC, base, thread+"/end-research", base); code != 403 || !v["ao-scratch-t-chat1"] {
		t.Errorf("a member's End research: %d, volume there %v", code, v["ao-scratch-t-chat1"])
	}
	code, page := send(t, ownerC, base, "/chat/deputy-owner/"+strconv.FormatInt(bare, 10)+"/end-research", base)
	if code != 200 || strings.Contains(page, `id="end-research"`) || !v["ao-scratch-t-chat1"] {
		t.Errorf("a chat with no workspace: %d, button %v, volume there %v", code, strings.Contains(page, `id="end-research"`), v["ao-scratch-t-chat1"])
	}
	if _, g := getPage(t, ownerC, base, thread); !strings.Contains(g, `id="end-research"`) {
		t.Fatalf("the owner's thread has no End research button:\n%s", g)
	}
	code, page = send(t, ownerC, base, thread+"/end-research", base)
	if code != 200 || v["ao-scratch-t-chat1"] || strings.Contains(page, `id="end-research"`) {
		t.Errorf("End research: %d, volume there %v, button still %v", code, v["ao-scratch-t-chat1"], strings.Contains(page, `id="end-research"`))
	}
	var live int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.research_scratch WHERE chat_id=$1 AND ended_at IS NULL`, chatID).Scan(&live)
	if live != 0 {
		t.Error("the workspace's row is still live")
	}
}

func getPage(t *testing.T, c *http.Client, base, path string) (int, string) {
	t.Helper()
	resp, err := c.Get(base + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}
