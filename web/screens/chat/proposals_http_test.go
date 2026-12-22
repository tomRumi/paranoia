package chat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	pkgchat "agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/webtest"
)

func login(t *testing.T, base, name string) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := webtest.PostForm(c, base+"/login", url.Values{"login": {name}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login %s: %v %v", name, resp, err)
	}
	return c
}

func send(t *testing.T, c *http.Client, base, path string, origin string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", base+path, strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// The routes of a held write, over HTTP with the real shell (login, origin check): the owner's Do it runs it once and a second POST finds it decided; Drop runs nothing; a member is refused
// and a request from another origin is refused, both before anything runs.
func TestDoItAndDropOverHTTPAreTheOwnersAndRunOnce(t *testing.T) {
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
	var chatID int64
	pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT id, $1 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, owner).Scan(&chatID)
	run, _, err := dbtest.InsertRun(ctx, pool, "attended-http", "rw", "", 971)
	if err != nil {
		t.Fatal(err)
	}
	pool.Exec(ctx, `UPDATE ao.runs SET chat_id=$2, attended=true, open_egress=true WHERE id=$1`, run, chatID)
	var ran []string
	ps := &deputy.Proposals{DB: pool, Exec: func(_ context.Context, p deputy.Proposal) (string, error) {
		ran = append(ran, p.Name)
		return "done it", nil
	}}
	do, _ := ps.Propose(ctx, run, deputy.SourceDeputy, "act", "", json.RawMessage(`{"action":"x"}`))
	drop, _ := ps.Propose(ctx, run, deputy.SourceDeputy, "comment_on_card", "", json.RawMessage(`{"card":"X-1","text":"t"}`))

	srv := core.New(pool, 1)
	Register(core.Env{Core: srv, DB: pool}, Deps{Chats: &pkgchat.Chats{R: &pkgchat.Runner{DB: pool}}, Checks: &deputy.Checks{DB: pool}, Proposals: ps})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	base := ts.URL
	path := func(id int64, verb string) string {
		return "/chat/deputy-owner/" + strconv.FormatInt(chatID, 10) + "/proposals/" + strconv.FormatInt(id, 10) + "/" + verb
	}
	ownerC, memberC := login(t, base, "boss"), login(t, base, "helper")
	dumpPage(t, ownerC, base, "/chat/deputy-owner/"+strconv.FormatInt(chatID, 10), do, ps, ctx, run)

	if code, _ := send(t, memberC, base, path(do, "do"), base); code != 403 || len(ran) != 0 {
		t.Errorf("a member's Do it: %d, ran %v", code, ran)
	}
	if code, _ := send(t, memberC, base, path(drop, "drop"), base); code != 403 {
		t.Errorf("a member's Drop: %d", code)
	}
	if code, _ := send(t, ownerC, base, path(do, "do"), "https://evil.example"); code == 200 || len(ran) != 0 {
		t.Errorf("a cross-origin Do it: %d, ran %v", code, ran)
	}
	if code, _ := send(t, ownerC, base, path(do, "do"), ""); code == 200 || len(ran) != 0 {
		t.Errorf("a Do it with no origin: %d, ran %v", code, ran)
	}
	code, page := send(t, ownerC, base, path(do, "do"), base)
	if code != 200 || len(ran) != 1 || !strings.Contains(page, "Done. Result: done it") || strings.Contains(page, `id="proposal-`+strconv.FormatInt(do, 10)+`"`) {
		t.Fatalf("the owner's Do it: %d, ran %v\n%s", code, ran, page)
	}
	if code, page := send(t, ownerC, base, path(do, "do"), base); len(ran) != 1 || !strings.Contains(page, "already decided") {
		t.Errorf("a second Do it: %d ran %v\n%s", code, ran, page)
	}
	if code, page := send(t, ownerC, base, path(drop, "drop"), base); code != 200 || len(ran) != 1 || !strings.Contains(page, "Nothing was done") {
		t.Errorf("Drop: %d ran %v\n%s", code, ran, page)
	}
	var st string
	pool.QueryRow(ctx, `SELECT status FROM ao.proposals WHERE id=$1`, drop).Scan(&st)
	if st != "dropped" {
		t.Errorf("the dropped proposal is %q", st)
	}
	// a proposal of another chat is not decidable through this chat's route
	if code, _ := send(t, ownerC, base, "/chat/deputy-owner/"+strconv.FormatInt(chatID, 10)+"/proposals/999999/do", base); len(ran) != 1 || code == 0 {
		t.Errorf("an unknown proposal: ran %v", ran)
	}
}

// dumpPage writes the thread page with its stylesheets inlined to $AO_SHOT_DIR/chat-proposal.html when that is set (a browser check of the layout; nothing otherwise). It first adds a long
// proposal, so the page is the one that overflowed.
func dumpPage(t *testing.T, c *http.Client, base, path string, _ int64, ps *deputy.Proposals, ctx context.Context, run int64) {
	dir := os.Getenv("AO_SHOT_DIR")
	if dir == "" {
		return
	}
	long := `{"text":"` + strings.Repeat("a-very-long-unbroken-argument-", 40) + `","url":"https://example.test/` + strings.Repeat("path/", 60) + `"}`
	ps.Propose(ctx, run, deputy.SourceToolServer, "crm", "send_message", json.RawMessage(long))
	resp, err := c.Get(base + path)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(b)
	for _, m := range regexp.MustCompile(`<link[^>]+href="([^"]+\.css[^"]*)"[^>]*>`).FindAllStringSubmatch(page, -1) {
		r, err := c.Get(base + m[1])
		if err != nil {
			continue
		}
		css, _ := io.ReadAll(r.Body)
		r.Body.Close()
		page = strings.Replace(page, m[0], "<style>"+string(css)+"</style>", 1)
	}
	os.WriteFile(filepath.Join(dir, "chat-proposal.html"), []byte(page), 0o644)
}
