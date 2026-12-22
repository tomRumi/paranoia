package work

import (
	"html/template"
	"strings"
	"testing"

	"agent_orchestrator/web/core"
)

// M6.2 part 3 (design 4.6, 13.4): the Restore button of the card page. It is drawn only when the page says the owner may restore (CanRestore: an owner login, a card with a restore point, no run going),
// first as a link to a confirm step, and the confirm names both points and what each undoes, each as its own submit button.
func TestTheRestoreButtonAsksFirstAndNamesBothPoints(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))
	panel := func(vm cardPage) string { return string(w.render("card_panel", &vm)) }
	pts := []restoreVM{{Point: "start", Label: "the point before Implement", What: "Undoes everything this card wrote on the target.", Taken: "3m"}, {Point: "gate", Label: "the point at the publish gate", What: "Undoes only what changed after the gate.", Taken: "1m"}}
	if s := panel(cardPage{Key: "DEMO-3", Restore: pts}); strings.Contains(s, `id="restore"`) {
		t.Errorf("a page that does not allow Restore draws the button:\n%s", s)
	}
	closed := panel(cardPage{Key: "DEMO-3", CanRestore: true, Restore: pts})
	if !strings.Contains(closed, `id="restore"`) || strings.Contains(closed, `id="restore-box"`) || strings.Contains(closed, `id="restore-start"`) {
		t.Errorf("the owner sees the Restore link and no confirm yet:\n%s", closed)
	}
	open := panel(cardPage{Key: "DEMO-3", CanRestore: true, RestoreOpen: true, Restore: pts})
	for _, want := range []string{`id="restore-box"`, `action="/cards/DEMO-3/restore"`, `id="restore-start"`, `value="start"`, `id="restore-gate"`, `value="gate"`, `id="restore-cancel"`, "Undoes everything this card wrote", "Undoes only what changed after the gate"} {
		if !strings.Contains(open, want) {
			t.Errorf("the confirm lacks %s:\n%s", want, open)
		}
	}
}

// D17, writes visible: a run that wrote no note shows "learned nothing" on the card, one that did shows the count, and what happened to the recall at its start is said too. The count is the gateway's
// (ao.run_memory, migration 0103), so the words are chosen from numbers only; a run still going is not called a failure to learn.
func TestTheCardSaysWhatAFinishedRunLearned(t *testing.T) {
	for _, c := range []struct {
		finished bool
		notes    int
		recall   string
		want     string
	}{
		{true, 0, "", "learned nothing"},
		{true, 1, "", "learned 1 note"},
		{true, 3, "ok", "learned 3 notes · memory recalled at the start"},
		{true, 0, "unavailable", "learned nothing · memory was unavailable at the start"},
		{true, 0, "empty", "learned nothing · memory had nothing for it at the start"},
		{false, 0, "", ""},
		{false, 0, "ok", "memory recalled at the start"},
	} {
		if got := memoryLine(c.finished, c.notes, c.recall); got != c.want {
			t.Errorf("finished=%v notes=%d recall=%q: got %q, want %q", c.finished, c.notes, c.recall, got, c.want)
		}
	}
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))
	page := string(w.render("card_panel", &cardPage{Key: "DEMO-3", Runs: []runVM{{ID: 7, Agent: "engineer", Node: "Build", Provider: "p", Icon: "ok", Memory: "learned nothing"}}}))
	if !strings.Contains(page, "learned nothing") {
		t.Errorf("the execution log does not show it:\n%s", page)
	}
}

// Other screens' sections (core.SlotCardSide, core.SlotCardMain) draw at their stated places: the side panel's after Execution log, the main column's before Activity.
func TestCardSectionsDrawAtTheirPlaces(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))
	s := string(w.render("card_page", &cardPage{Key: "DEMO-3", Env: &envVM{Name: "e"}, Side: `<div id="x-side"></div>`, Main: `<div id="x-main"></div>`}))
	at := func(sub string) int {
		i := strings.Index(s, sub)
		if i < 0 {
			t.Fatalf("no %s in:\n%s", sub, s)
		}
		return i
	}
	if !(at("Execution log") < at(`id="x-side"`) && at(`id="x-side"`) < at(">Environment</h3>")) {
		t.Error("the side section is not between Execution log and Environment")
	}
	if !(at(`id="card-body"`) < at(`id="x-main"`) && at(`id="x-main"`) < at(">Activity<")) {
		t.Error("the main section is not between the notes and Activity")
	}
}

// The edit form carries the scope beside the notes; a scope edit in the Activity keeps the text it replaced, line by line.
func TestTheEditFormHasTheScopeAndTheActivityKeepsThePreviousText(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))
	scope := "In: the header.\nOut: the footer."
	s := string(w.render("card_page", &cardPage{Key: "DEMO-3", Editing: true, Body: "notes", Scope: scope, Env: &envVM{Name: "e"}}))
	for _, want := range []string{`name="scope"`, `>Scope</label>`, `name="body"`} {
		if !strings.Contains(s, want) {
			t.Errorf("the edit form lacks %s:\n%s", want, s)
		}
	}
	if !strings.Contains(s, `<form method="post" action="/cards/DEMO-3/edit"`) || strings.Count(s, `name="scope"`) != 1 {
		t.Error("the scope belongs to the one edit form")
	}
	row := string(w.render("activity_row", actVM{ID: 7, Kind: "card", Who: "owner", Text: "edited the scope", Scope: true, PrevLines: []string{"A1: old", "second line"}}))
	if !strings.Contains(row, "Previous text") || !strings.Contains(row, "A1: old<br>second line<br>") {
		t.Errorf("the scope row keeps the previous text:\n%s", row)
	}
	if plain := string(w.render("activity_row", actVM{ID: 8, Kind: "card", Who: "owner", Text: "edited the title or notes"})); strings.Contains(plain, "Previous text") {
		t.Error("other rows carry no previous text")
	}
}

// Review follow-ups for the card page.
func TestTheReadViewShowsTheScopeAndTheEditFormGuardsAgainstAStaleSave(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))
	scope := "In: the header.\nOut: the footer."
	read := string(w.render("card_page", &cardPage{Key: "DEMO-3", Body: "notes", Scope: scope, Env: &envVM{Name: "e"}}))
	for _, want := range []string{`id="card-scope"`, "In: the header.", `id="card-criteria"`, `aria-label="Edit title, notes and scope"`} {
		if !strings.Contains(read, want) {
			t.Errorf("the read view lacks %s:\n%s", want, read)
		}
	}
	edit := string(w.render("card_page", &cardPage{Key: "DEMO-3", Editing: true, Scope: scope, Env: &envVM{Name: "e"}}))
	if !strings.Contains(edit, `name="scope_loaded"`) {
		t.Error("the edit form carries the scope it loaded")
	}
	empty := string(w.render("activity_row", actVM{ID: 7, Kind: "card", Who: "architect", Text: "edited the scope", Scope: true, PrevLines: previousLines("")}))
	if !strings.Contains(empty, "(empty)") {
		t.Errorf("a first write shows (empty) as the previous text:\n%s", empty)
	}
}

func TestOnlyAChangedScopeIsSaved(t *testing.T) {
	same := "A1: x\r\nA2: y"
	if scopeToSave(same, "A1: x\nA2: y") != nil {
		t.Error("a textarea that equals the loaded scope (whatever its line endings) saves no scope")
	}
	if p := scopeToSave("A1: changed", "A1: x"); p == nil || *p != "A1: changed" {
		t.Errorf("a changed scope is saved: %v", p)
	}
}
