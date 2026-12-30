package work

import (
	"context"
	"html"
	"io"
	"net/url"
	"strings"
	"testing"

	"agent_orchestrator/web/webtest"
)

// PAR-41: the owner closes a Backlog card on its page, finds it behind the Backlog's "Closed N" and reopens it.
func TestTheOwnerClosesFindsAndReopensACard(t *testing.T) {
	ctx, pool, c, base := waitsWorldWith(t, true)
	key, _ := waitCard(t, ctx, pool, "no longer needed", "idle", "", "", "")
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET stage_key='backlog', backlog_list='qualified' WHERE title='no longer needed'`); err != nil {
		t.Fatal(err)
	}
	get := func(path string) string {
		t.Helper()
		resp, err := c.Get(base + path)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %v %v", path, resp, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	post := func(path string, form url.Values) (int, string) {
		t.Helper()
		resp, err := webtest.PostForm(c, base+path, form)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	has := func(page, body string, want bool, words ...string) {
		t.Helper()
		for _, w := range words {
			if strings.Contains(body, w) != want {
				t.Errorf("%s: contains %q = %v, want %v", page, w, !want, want)
			}
		}
	}
	tile := `data-card="` + key + `"`
	has("board", get("/board/demo"), true, tile)
	has("board", get("/board/demo"), false, `id="closed-link"`)
	has("card", get("/card/"+key), true, `id="card-close"`)
	has("card", get("/card/"+key+"?close=1"), true, `id="close-box"`, "Merged into another card")

	if code, body := post("/cards/"+key+"/close", url.Values{}); code != 422 || !strings.Contains(body, "Choose why") {
		t.Errorf("a close with no reason: %d", code)
	}
	if code, body := post("/cards/"+key+"/close", url.Values{"why": {"merged"}, "into": {"DEMO-999"}}); code != 422 || !strings.Contains(body, "There is no card DEMO-999") {
		t.Errorf("merged into nothing: %d", code)
	}
	if code, _ := post("/cards/"+key+"/close", url.Values{"why": {"elsewhere"}, "note": {"done in the <other> repository"}}); code != 303 {
		t.Fatalf("close: %d", code)
	}
	board := get("/board/demo")
	has("board", board, false, tile)
	has("board", board, true, `id="closed-link"`, ">Closed 1</a>")
	has("closed list", get("/board/demo/closed"), true, `data-closed="`+key+`"`, "no longer needed", "done elsewhere", "by boss", "done in the &lt;other&gt; repository", ">Reopen<")
	page := get("/card/" + key)
	has("closed card", page, true, `id="closed-banner"`, `id="card-reopen"`)
	has("closed card", page, false, `id="card-start"`, `id="card-stage"`, `id="card-close"`)
	if code, body := post("/cards/"+key+"/move", url.Values{"to": {"build"}}); code != 409 || !strings.Contains(body, "is closed. Reopen it first.") {
		t.Errorf("a closed card was moved: %d", code)
	}
	if code, body := post("/board/demo/move", url.Values{"card": {key}, "to": {"backlog"}, "list": {"qualified"}, "cmd": {"x1"}}); code == 303 || !strings.Contains(body, "Reopen it first") {
		t.Errorf("a closed card changed its list: %d", code)
	}
	if code, _ := post("/cards/"+key+"/reopen", nil); code != 303 {
		t.Fatalf("reopen: %d", code)
	}
	has("board", get("/board/demo"), true, tile)
	has("board", get("/board/demo"), false, `id="closed-link"`)
	has("closed list", get("/board/demo/closed"), true, `id="closed-none"`)
	has("card", get("/card/"+key), true, "reopened the card into Keep for later")
	has("card", get("/card/"+key), false, `id="parent-waits"`)

	// a subtask reopened while its parent waits: the page says so and offers no Close, which would be refused
	if code, _ := post("/cards/"+key+"/close", url.Values{"why": {"unwanted"}}); code != 303 {
		t.Fatalf("close again: %d", code)
	}
	parent, _ := waitCard(t, ctx, pool, "the parent", "waiting_children", "", "", "")
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET parent_card_id=(SELECT id FROM ao.cards WHERE title='the parent'), child_position=1 WHERE title='no longer needed'`); err != nil {
		t.Fatal(err)
	}
	if code, _ := post("/cards/"+key+"/reopen", nil); code != 303 {
		t.Fatalf("reopen a subtask: %d", code)
	}
	waiting := get("/card/" + key)
	has("reopened subtask", waiting, true, `id="parent-waits"`, parent+"</a> is waiting for this subtask")
	has("reopened subtask", waiting, false, `id="card-close"`)
}

// PAR-281: the board names the project's own workflow and the template it was copied from, and links to it (the two share a display name).
func TestTheBoardLinksTheProjectsOwnWorkflow(t *testing.T) {
	_, pool, c, base := waitsWorldWith(t, true)
	var from string
	if err := pool.QueryRow(context.Background(), `SELECT t.slug FROM ao.projects p JOIN ao.workflow_versions v ON v.workflow_id=p.workflow_id AND v.template_version_id IS NOT NULL JOIN ao.workflow_versions tv ON tv.id=v.template_version_id JOIN ao.workflows t ON t.id=tv.workflow_id WHERE p.slug='demo' LIMIT 1`).Scan(&from); err != nil {
		t.Fatal(err)
	}
	page := html.UnescapeString(get(t, c, base+"/board/demo"))
	for _, want := range []string{`href="/workflows/project-demo"`, "demo's own workflow, copied from " + from + "</span></a>"} {
		if !strings.Contains(page, want) {
			t.Errorf("the board lacks %q", want)
		}
	}
}
