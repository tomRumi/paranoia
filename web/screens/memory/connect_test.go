package memory_test

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
	memscreen "agent_orchestrator/web/screens/memory"
	"agent_orchestrator/web/webtest"
)

// Paranoia works without a memory service (owner, 2026-12-17). Where none is connected the Memory page says so, and the owner gets one button, Connect harness-memory, which
// asks the box to attach it (the request file with the kind "memory"); a member sees the words but no button and is refused the POST. Where the box takes no requests from the
// page, the owner reads what to do instead; where memory is connected, the box is not shown.
func TestTheMemoryPageConnectsHarnessMemoryWhereNoneIsConnected(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	t.Setenv("AO_DEPLOY_REQUEST", filepath.Join(dir, "run", "request"))
	t.Setenv("AO_DEPLOY_STATUS", filepath.Join(dir, "status.json"))
	t.Setenv("AO_MEMORY_URL", "")
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	for login, role := range map[string]string{"boss": "owner", "guest": "member"} {
		hash, _ := core.HashPassword("a long enough password")
		var id int64
		pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user',$1) RETURNING id`, login).Scan(&id)
		pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,$2,$2,$3,$4)`, id, login, role, hash)
	}
	srv := core.New(pool, 1)
	memscreen.Register(memscreen.Deps{Core: srv, DB: pool})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	login := func(who string) *http.Client {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {who}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
			t.Fatalf("login %s", who)
		}
		return c
	}
	do := func(c *http.Client, method, path string) (int, string) {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(""))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", ts.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	boss, guest := login("boss"), login("guest")
	// the box takes no requests: words, no button
	_, body := do(boss, "GET", "/memory")
	if !strings.Contains(body, "No memory service is connected") || strings.Contains(body, "data-connect") || !strings.Contains(body, "ops/memory/attach.sh") {
		t.Errorf("no request directory: the page %q", body)
	}
	os.MkdirAll(filepath.Join(dir, "run"), 0o755)
	_, body = do(boss, "GET", "/memory")
	if !strings.Contains(body, "Connect harness-memory") || !strings.Contains(body, "data-connect") {
		t.Errorf("the owner's page lacks the button: %q", body)
	}
	if _, body = do(guest, "GET", "/memory"); !strings.Contains(body, "No memory service is connected") || strings.Contains(body, "data-connect") {
		t.Errorf("the member's page: %q", body)
	}
	if code, _ := do(guest, "POST", "/memory/connect"); code != 403 {
		t.Errorf("a member's POST: %d", code)
	}
	if code, _ := do(boss, "POST", "/memory/connect"); code != 303 {
		t.Fatalf("the owner's POST: %d", code)
	}
	if k := (ops.Deploy{}).RequestKind(); k != "memory" {
		t.Errorf("the request's kind: %q", k)
	}
	if _, body = do(boss, "GET", "/memory"); !strings.Contains(body, "waits for the box") || strings.Contains(body, "data-connect") {
		t.Errorf("after the request: %q", body)
	}
	t.Setenv("AO_MEMORY_URL", "http://127.0.0.1:8766")
	if _, body = do(boss, "GET", "/memory"); strings.Contains(body, "No memory service is connected") {
		t.Errorf("memory connected, the page still offers it")
	}
}
