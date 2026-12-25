package work

import (
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// The tags end to end over the app: a card made with tags, the board and its address filtered by one, the filter kept by a drag and a refused drag, the card page's add and remove.
func TestTagsOnTheBoardAndTheCardPage(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	q := func(sql string, a ...any) (s string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT coalesce((`+sql+`)::text,'')`, a...).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	mk := func(title string, tags ...string) string {
		t.Helper()
		if code, body := postForm(t, c, base, "/cards", url.Values{"title": {title}, "project": {"demo"}, "list": {"later"}, "tag": tags}); code >= 400 {
			t.Fatalf("new card: %d %s", code, body)
		}
		return q(`SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.title=$1`, title)
	}
	a := mk("Alpha card", "UI", "Shop, Blog")
	b := mk("Beta card")
	ui := q(`SELECT id FROM ao.tags WHERE name='UI'`)
	// on the board only cards in the working stages show
	if _, err := pool.Exec(ctx, `UPDATE ao.cards SET stage_key='build' WHERE title IN ('Alpha card','Beta card')`); err != nil {
		t.Fatal(err)
	}

	all := get(t, c, base+"/board/demo")
	for _, want := range []string{"Alpha card", "Beta card", `id="tagrow"`, `href="/board/demo?tag=` + ui + `"`, ">Blog</a>", ">Shop</a>"} {
		if !strings.Contains(all, want) {
			t.Fatalf("board lacks %q", want)
		}
	}
	filtered := get(t, c, base+"/board/demo?tag="+ui)
	if !strings.Contains(filtered, "Alpha card") || strings.Contains(filtered, "Beta card") {
		t.Fatal("the filter does not leave exactly the tagged card")
	}
	if !regexp.MustCompile(`hx-sse:connect="/events\?board=demo&(amp;)?scope=[a-z]*&(amp;)?tag=` + ui + `"`).MatchString(filtered) {
		t.Error("the live address loses the tag")
	}
	for _, scope := range []string{"working", "blocked"} {
		if !strings.Contains(filtered, "scope="+scope+"&amp;tag="+ui) {
			t.Errorf("the %s pill loses the tag", scope)
		}
	}
	if gone := get(t, c, base+"/board/demo?tag=999999"); !strings.Contains(gone, "That tag no longer exists.") || strings.Contains(gone, "Alpha card") {
		t.Error("a tag that does not exist must say so and show no card")
	}

	// a drag under the filter keeps it; so does a refused one, in its Dismiss link too
	move := func(to string) (int, string) {
		return postForm(t, c, base, "/board/demo/move", url.Values{"card": {a}, "to": {to}, "tag": {ui}, "scope": {"all"}, "cmd": {"c-" + to}})
	}
	code, body := move("no-such-stage")
	if code < 400 || strings.Contains(body, "Beta card") || !strings.Contains(body, `href="/board/demo?scope=all&amp;tag=`+ui+`">Dismiss</a>`) {
		t.Fatalf("refused drag: %d, filter or Dismiss link lost", code)
	}
	code, body = postForm(t, c, base, "/board/demo/move", url.Values{"card": {a}, "list": {"later"}, "to": {""}, "tag": {ui}})
	if strings.Contains(body, "Beta card") {
		t.Fatalf("drag answer %d lost the filter", code)
	}

	// the card page
	cardTags := func(v url.Values) int {
		code, _ := postForm(t, c, base, "/cards/"+b+"/tags", v)
		return code
	}
	if code := cardTags(url.Values{"add": {"ui"}}); code != 303 {
		t.Fatalf("add: %d", code)
	}
	page := get(t, c, base+"/card/"+b)
	for _, want := range []string{`id="card-tags"`, `aria-label="Remove the tag UI"`, `href="/board/demo?tag=` + ui + `"`, `<option value="Shop">`} {
		if !strings.Contains(page, want) {
			t.Fatalf("card page lacks %q", want)
		}
	}
	if code := cardTags(url.Values{"add": {strings.Repeat("x", 41)}}); code != 422 {
		t.Errorf("a too long name: %d", code)
	}
	if code := cardTags(url.Values{"remove": {ui}}); code != 303 {
		t.Fatalf("remove: %d", code)
	}
	if got := q(`SELECT string_agg(h.summary, ' / ' ORDER BY h.id) FROM ao.history h JOIN ao.actors x ON x.id=h.actor_id JOIN ao.cards k ON k.id=h.card_id WHERE h.action='card.tags_edited' AND x.name='boss' AND k.title='Beta card'`); got != "added the tag UI / removed the tag UI" {
		t.Errorf("history: %q", got)
	}

	// a refused New card dialog keeps the typed tags
	code, body = postForm(t, c, base, "/cards", url.Values{"title": {"No criterion"}, "project": {"demo"}, "tag": {"UI", "Fresh"}})
	if code != 422 || !strings.Contains(body, `value="Fresh"`) || !strings.Contains(body, `value="UI"`) {
		t.Errorf("refused dialog: %d, typed tags lost", code)
	}
}
