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
	"strconv"
	"strings"
	"testing"

	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
)

// The New card dialog takes the scope text and the acceptance criteria (one per line) with the card: one transaction, the scope's history row as the card page's edit writes it, a row per criterion.
// The card page then shows them as the owner's table, and the owner adds, edits, reorders, deletes and grades rows by hand; every change is a version she can restore, a deleted row too.
func TestNewCardTakesScopeWithItsCriteriaAndTheOwnerEditsTheTable(t *testing.T) {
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
	srv := core.New(pool, 1)
	Register(Deps{Core: srv, DB: pool, Cards: &store.Cards{DB: pool}})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {"boss"}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v %v", resp, err)
	}
	send := func(method, path string, v url.Values) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", ts.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header.Get("Location")
	}

	_, dlg, _ := send("GET", "/cards/new", nil)
	for _, want := range []string{`name="scope"`, `name="criteria"`, "Acceptance criteria, one per line"} {
		if !strings.Contains(dlg, want) {
			t.Errorf("the dialog lacks %q", want)
		}
	}
	if strings.Contains(dlg, "scope-count") {
		t.Error("the dialog still has the A-line counter")
	}
	code, _, loc := send("POST", "/cards", url.Values{"title": {"Mobile menu"}, "project": {"demo"}, "scope": {"The header only."}, "criteria": {"the menu does not cover the logo\r\n\r\nit opens on tap"}})
	if code != 303 || !strings.Contains(loc, "?added=") {
		t.Fatalf("create: %d %q", code, loc)
	}
	key := loc[strings.Index(loc, "added=")+6:]
	table := func() string {
		t.Helper()
		var s string
		pool.QueryRow(ctx, `SELECT coalesce(string_agg(id||'='||text||'='||coalesce(passed::text,'-'), '; ' ORDER BY ordinal),'') FROM ao.card_criteria WHERE card=(SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1)`, key).Scan(&s)
		return s
	}
	if got := table(); got != "A1=the menu does not cover the logo=-; A2=it opens on tap=-" {
		t.Fatalf("the dialog's lines are rows, a blank line is none: %q", got)
	}
	_, card, _ := send("GET", "/card/"+key, nil)
	for _, want := range []string{`id="card-scope"`, "The header only.", `id="card-criteria"`, `data-crit="A1"`, `data-crit="A2"`, "not tested"} {
		if !strings.Contains(card, want) {
			t.Errorf("the card page lacks %q", want)
		}
	}
	edit := func(v url.Values) {
		t.Helper()
		if code, body, _ := send("POST", "/cards/"+key+"/criteria", v); code != 303 {
			t.Fatalf("%v: %d %s", v, code, body)
		}
	}
	edit(url.Values{"op": {"add"}, "text": {"the menu closes on a second tap"}})
	edit(url.Values{"op": {"edit"}, "id": {"A2"}, "text": {"it opens on a tap"}})
	edit(url.Values{"op": {"pass"}, "id": {"A1"}})
	edit(url.Values{"op": {"edit"}, "id": {"A1"}, "text": {"the menu does not cover the logo at 375 px"}}) // a graded row whose words change is not tested again, and says so
	_, card, _ = send("GET", "/card/"+key, nil)
	if !strings.Contains(card, `id="crit-changed-A1">changed since graded`) || strings.Contains(card, `id="crit-changed-A2"`) {
		t.Error("an edited row that had a grade must say, as visible text, that it changed since graded; a row never graded must not (R6-17)")
	}
	if i := strings.Index(card, `id="crit-state-A2"`); i < 0 || !strings.Contains(card[i:i+80], "not tested") {
		t.Error("a row never graded stays not tested")
	}
	edit(url.Values{"op": {"clear"}, "id": {"A1"}})
	edit(url.Values{"op": {"edit"}, "id": {"A1"}, "text": {"the menu does not cover the logo"}})
	edit(url.Values{"op": {"down"}, "id": {"A1"}})
	edit(url.Values{"op": {"pass"}, "id": {"A2"}})
	edit(url.Values{"op": {"fail"}, "id": {"A3"}})
	if got, want := table(), "A2=it opens on a tap=true; A1=the menu does not cover the logo=-; A3=the menu closes on a second tap=false"; got != want {
		t.Fatalf("add, edit, reorder and grade: got %q want %q", got, want)
	}
	_, card, _ = send("GET", "/card/"+key, nil)
	if !strings.Contains(card, "passed") || !strings.Contains(card, "by boss") {
		t.Error("a grade shows who set it")
	}
	// the Pass cell is one button that cycles not tested -> pass -> fail -> not tested: A2 is passed, so its button sends fail; A3 is failed, so its button clears
	for id, want := range map[string]string{"A2": `value="fail"`, "A3": `value="clear"`, "A1": `value="pass"`} {
		if i := strings.Index(card, `id="crit-state-`+id+`"`); i < 0 || !strings.Contains(card[i:i+90], want) {
			t.Errorf("the Pass button of %s should carry %s", id, want)
		}
	}
	edit(url.Values{"op": {"clear"}, "id": {"A2"}})
	edit(url.Values{"op": {"delete"}, "id": {"A3"}})
	if got := table(); got != "A2=it opens on a tap=-; A1=the menu does not cover the logo=-" {
		t.Fatalf("clear and delete: %q", got)
	}
	_, card, _ = send("GET", "/card/"+key, nil)
	if !strings.Contains(card, `id="criteria-deleted"`) || !strings.Contains(card, "the menu closes on a second tap") {
		t.Error("a deleted row is listed with its last version, to restore")
	}
	var version int64
	pool.QueryRow(ctx, `SELECT id FROM ao.history WHERE action='card.criteria_edited' AND summary='deleted criterion A3' AND card_id=(SELECT c.id FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1)`, key).Scan(&version)
	edit(url.Values{"op": {"restore"}, "version": {strconv.FormatInt(version, 10)}})
	if got := table(); !strings.HasSuffix(got, "; A3=the menu closes on a second tap=false") {
		t.Errorf("the deleted row is back with its grade: %q", got)
	}
	if code, _, _ := send("POST", "/cards/"+key+"/criteria", url.Values{"op": {"edit"}, "id": {"A1"}, "text": {" "}}); code != 422 {
		t.Errorf("an empty criterion is refused in words, got %d", code)
	}
	var n int
	var before, after string
	if err := pool.QueryRow(ctx, `SELECT count(*), coalesce(max(before->>'scope_md'),'x'), coalesce(max(after->>'scope_md'),'') FROM ao.history h JOIN ao.cards c ON c.id=h.card_id WHERE h.action='card.scope_edited' AND c.title='Mobile menu'`).Scan(&n, &before, &after); err != nil || n != 1 || before != "" || after != "The header only." {
		t.Errorf("history row for the scope: n=%d before=%q after=%q err=%v", n, before, after, err)
	}
	// without a scope: no scope row
	send("POST", "/cards", url.Values{"title": {"No scope"}, "project": {"demo"}, "list": {"later"}})
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history h JOIN ao.cards c ON c.id=h.card_id WHERE h.action='card.scope_edited' AND c.title='No scope'`).Scan(&n)
	if n != 0 {
		t.Errorf("a card without scope got %d scope rows", n)
	}
	// a card with no criteria (an old one: no data migration) keeps its text and shows an empty table
	var noScope string
	pool.QueryRow(ctx, `SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.title='No scope'`).Scan(&noScope)
	pool.Exec(ctx, `DELETE FROM ao.card_criteria WHERE card=(SELECT id FROM ao.cards WHERE title='No scope')`)
	if _, body, _ := send("GET", "/card/"+noScope, nil); !strings.Contains(body, `id="criteria-none"`) || !strings.Contains(body, `id="crit-add"`) {
		t.Error("a card with no criteria shows an empty table the owner can add to")
	}
}
