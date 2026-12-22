package work

import (
	"agent_orchestrator/web/webtest"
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

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
)

// D17, writes visible, through the real card query (cardData): a finished run whose gateway record holds no learn call reads "learned nothing" on the card page, and one learn call on a server that
// keeps notes turns it into "learned 1 note". Change the query's join on ao.run_memory and this fails. Needs the database: NOT SEEN on the Mac.
func TestTheCardPageSaysLearnedNothingFromTheGatewaysRecord(t *testing.T) {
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
	var owner int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','boss') RETURNING id`).Scan(&owner)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,'boss','boss','owner',$2)`, owner, hash); err != nil {
		t.Fatal(err)
	}
	runID, _, err := dbtest.InsertRun(ctx, pool, "k-learned", "rw", "", 902)
	if err != nil {
		t.Fatal(err)
	}
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`UPDATE ao.runs SET status='ok', recall_status='ok' WHERE id=$1`, runID)
	x(`INSERT INTO ao.mcp_servers(name, transport, url, ro_strategy, require_tools, keeps) VALUES ('project_memory','http','http://x/mcp','no_writes','{}',true)`)

	srv := core.New(pool, 1)
	Register(Deps{Core: srv, DB: pool, Cards: &store.Cards{DB: pool}})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {"boss"}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v %v", resp, err)
	}
	page := func() string {
		t.Helper()
		resp, err := c.Get(ts.URL + "/card/DEMO-902")
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("/card/DEMO-902: %v %v", resp, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return string(b)
	}
	if p := page(); !strings.Contains(p, "learned nothing · memory recalled at the start") {
		t.Errorf("a finished run with no learn call does not read \"learned nothing\":\n%s", p)
	}
	x(`INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status) VALUES ($1,'project_memory','learn','read',true,'ok')`, runID)
	if p := page(); !strings.Contains(p, "learned 1 note · memory recalled at the start") || strings.Contains(p, "learned nothing") {
		t.Errorf("the learn call in the gateway's record is not counted on the card:\n%s", p)
	}
}
