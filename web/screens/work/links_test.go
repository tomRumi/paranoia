package work

import (
	"agent_orchestrator/web/webtest"
	"context"
	"fmt"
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

// M7.5 (T-UXIDEA): a card filed from another card (a tester's idea, create_card) is linked both ways, and both card pages show it: the card under test lists the cards filed from it, the
// filed card names the card it came from. The text is the agent's, shown as data (escaped by the template). A subtask is marked as one, so the two kinds of link are not confused.
func TestBothCardPagesShowTheLinkOfAFiledCard(t *testing.T) {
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
	card := func(title, by string, from int64, subtask bool) (int64, string) {
		t.Helper()
		var id int64
		var no int
		if err := pool.QueryRow(ctx, `WITH n AS (UPDATE ao.projects SET next_card_no=next_card_no+1 WHERE slug='demo' RETURNING id, next_card_no-1 AS no)
			INSERT INTO ao.cards(project_id,no,title,stage_key,created_by,linked_from_card_id,parent_card_id,child_position)
			SELECT id,no,$1,'backlog',(SELECT id FROM ao.actors WHERE name=$2),NULLIF($3::bigint,0),CASE WHEN $4 THEN $3::bigint END,CASE WHEN $4 THEN 1 END FROM n RETURNING id, no`, title, by, from, subtask).Scan(&id, &no); err != nil {
			t.Fatal(err)
		}
		return id, fmt.Sprintf("DEMO-%d", no)
	}
	under, underKey := card("the card under test", "boss", 0, false)
	_, ideaKey := card("an <idea> of the tester", "tester", under, false)
	_, subKey := card("a step of it", "architect", under, true)
	_, otherKey := card("an unrelated card", "boss", 0, false)

	srv := core.New(pool, 1)
	Register(Deps{Core: srv, DB: pool, Cards: &store.Cards{DB: pool}})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {"boss"}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v %v", resp, err)
	}
	page := func(key string) string {
		t.Helper()
		resp, err := c.Get(ts.URL + "/card/" + key)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("/card/%s: %v %v", key, resp, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return string(b)
	}
	section := func(body string) string { // the links section of the page, so a key elsewhere on the page (a breadcrumb) does not count
		i := strings.Index(body, `id="card-links"`)
		if i < 0 {
			return ""
		}
		rest := body[i:]
		for _, end := range []string{`<div class="card mb-3"`, "</aside>"} {
			if j := strings.Index(rest, end); j >= 0 {
				return rest[:j]
			}
		}
		return rest
	}
	u := section(page(underKey))
	for _, want := range []string{`href="/card/` + ideaKey + `"`, "an &lt;idea&gt; of the tester", `href="/card/` + subKey + `"`, "subtask"} {
		if !strings.Contains(u, want) {
			t.Errorf("the card under test does not show %q in its links:\n%s", want, u)
		}
	}
	i := section(page(ideaKey))
	if !strings.Contains(i, `href="/card/`+underKey+`"`) || !strings.Contains(i, "the card under test") || !strings.Contains(i, "Filed from") {
		t.Errorf("the filed card does not name the card it came from:\n%s", i)
	}
	if o := page(otherKey); strings.Contains(o, `id="card-links"`) {
		t.Errorf("a card with no links draws an empty links section")
	}
}
