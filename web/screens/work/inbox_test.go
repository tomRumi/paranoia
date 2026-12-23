package work

import (
	"html/template"
	"strings"
	"testing"
	"time"
)

// F17: "now ago" is not English. The Inbox detail printed the list's short form ("now", "5m") followed by the word "ago".
func TestAgoWordsReadAsEnglish(t *testing.T) {
	cases := []struct {
		age  time.Duration
		want string
	}{
		{5 * time.Second, "just now"},
		{3 * time.Minute, "3m ago"},
		{5 * time.Hour, "5h ago"},
		{72 * time.Hour, "3d ago"},
	}
	for _, c := range cases {
		if got := agoWords(time.Now().Add(-c.age)); got != c.want {
			t.Errorf("%s old: %q, want %q", c.age, got, c.want)
		}
	}
}

// F12: the question of the engine (a waiting Decision) is drawn with its options as buttons for the owner, and without them for anyone else.
func TestADecisionItemShowsItsOptionsAsButtonsToTheOwnerOnly(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(funcs()).ParseFS(tplFS, "templates/*.html"))
	item := func(canDecide bool) string {
		vm := &inboxVM{Item: &inboxItem{ID: 7, Kind: "decision", Title: "DEMO-3: the spec needs a person", Card: "DEMO-3", Project: "demo", CanDecide: canDecide, Cmd: "inbox7", Pane: paneOf(paneRequest{id: 7, kind: "decision", decisionKind: "engine", title: "DEMO-3: the spec needs a person", raw: []byte(`["continue","stop"]`)}, nil, canDecide)}}
		return string(w.render("inbox_page", vm))
	}
	owner := item(true)
	for _, want := range []string{`id="decide-continue"`, `id="decide-stop"`, `action="/inbox/7/decide"`} {
		if !strings.Contains(owner, want) {
			t.Errorf("the owner's page lacks %s:\n%s", want, owner)
		}
	}
	if member := item(false); strings.Contains(member, "decide-continue") || !strings.Contains(member, "Only the owner can answer") {
		t.Errorf("a member must see no buttons and be told why:\n%s", member)
	}
	if strings.Contains(owner, `value="words"`) {
		t.Error("an engine question is answered with one of its options, not in words alone")
	}
}

// fn-decisions: an agent's Decision that offers no options is answered in words, through the same decide route; one with options keeps its buttons.
func TestADecisionWithNoOptionsIsAnsweredInWords(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(funcs()).ParseFS(tplFS, "templates/*.html"))
	page := string(w.render("inbox_page", &inboxVM{Item: &inboxItem{ID: 9, Kind: "decision", Title: "Which wording?", Card: "DEMO-4", Project: "demo", CanDecide: true, Cmd: "inbox9", Pane: paneOf(paneRequest{id: 9, kind: "decision", title: "Which wording?", raw: []byte(`[]`)}, nil, true)}}))
	for _, want := range []string{`id="decide-box"`, `action="/inbox/9/decide"`, `name="reason"`, `value="words"`, `href="/card/DEMO-4"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the words form lacks %s:\n%s", want, page)
		}
	}
	if strings.Contains(page, `id="decide-`+`continue"`) {
		t.Error("no option buttons for a Decision that offers none")
	}
}

// The Decisions list links an open Decision to its Inbox item (the one place it is answered) and to its card; a decided one shows the answer.
func TestTheDecisionsListLinksToTheInbox(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(funcs()).ParseFS(tplFS, "templates/*.html"))
	open := string(w.render("decisions_page", &decisionsVM{Open: true, Table: w.decisionsTable(true, []decisionRow{{ID: 5, Item: 12, Title: "Keep the buttons?", Card: "DEMO-2", Status: "waiting", Options: []string{"yes", "no"}}})}))
	for _, want := range []string{`href="/inbox/12"`, `href="/card/DEMO-2"`, "D-5 Keep the buttons?"} {
		if !strings.Contains(open, want) {
			t.Errorf("the open list lacks %s:\n%s", want, open)
		}
	}
	done := string(w.render("decisions_page", &decisionsVM{Table: w.decisionsTable(false, []decisionRow{{ID: 6, Title: "Tone?", Status: "decided", Chosen: "plain"}})}))
	if !strings.Contains(done, `<div class="small fw-semibold">plain</div>`) || strings.Contains(done, "/inbox/") {
		t.Errorf("a decided Decision shows its answer and no Decide link:\n%s", done)
	}
}

// The Decisions list is a table with a header row: Decided shows who decided (the owner with the login, the deputy DO with its agent name, a dash for a row from before decided_by was filled),
// Waiting for you has the same columns without Decided by, and neither shows the green status badge.
func TestTheDecisionsListHasItsColumnsAndTellsOwnerFromDeputy(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	key, _ := waitCard(t, ctx, pool, "decided card", "running", "writing", "", "")
	if _, err := pool.Exec(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('agent','deputy-x')`); err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct{ title, by string }{{"Owner took it", "boss"}, {"Deputy took it", "deputy-x"}, {"Old row", ""}} {
		if _, err := pool.Exec(ctx, `INSERT INTO ao.decisions(project_id,card_id,kind,title,options,chosen,status,raised_by,decided_by,decided_at)
			SELECT c.project_id,c.id,'choice',$2,'["a","b"]','a','decided',(SELECT id FROM ao.actors WHERE name='boss'),(SELECT id FROM ao.actors WHERE name=nullif($3,'')),now()
			FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix||'-'||c.no=$1`, key, d.title, d.by); err != nil {
			t.Fatal(err)
		}
	}
	page := get(t, c, base+"/decisions?f=decided")
	for _, want := range []string{">Decision<", ">Options<", ">Raised by<", ">Decided by<", ">Project<", ">Card<", ">When<"} {
		if !strings.Contains(page, `<thead>`) || !strings.Contains(page, want) {
			t.Errorf("the Decided header lacks %s", want)
		}
	}
	row := func(title string) string {
		i := strings.Index(page, title)
		if i < 0 {
			t.Fatalf("no row %q:\n%s", title, page)
		}
		rest := page[i:]
		if j := strings.Index(rest, `<tr`); j > 0 {
			rest = rest[:j]
		}
		return rest
	}
	for title, want := range map[string]string{"Owner took it": `data-label="Decided by">owner boss<`, "Deputy took it": `data-label="Decided by">DO deputy-x<`, "Old row": `data-label="Decided by">—<`} {
		if r := row(title); !strings.Contains(r, want) || !strings.Contains(r, `data-label="Project">demo<`) || !strings.Contains(r, `href="/card/`+key+`"`) {
			t.Errorf("row %q lacks %s, the project or the card link:\n%s", title, want, r)
		}
	}
	if strings.Contains(page, `class="spill`) {
		t.Errorf("the Decided tab shows a status badge:\n%s", page)
	}
	if open := get(t, c, base+"/decisions"); strings.Contains(open, ">Decided by<") || !strings.Contains(open, ">Raised by<") {
		t.Errorf("Waiting for you has the same columns minus Decided by:\n%s", open)
	}
}
