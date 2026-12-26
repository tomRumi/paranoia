package work

import (
	"html/template"
	"strings"
	"testing"
)

// The panel offers the form only where the choice can be made, and says who left what out and why (PAR-56).
func TestThePanelSaysWhoWorksOnTheCard(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(funcs()).ParseFS(tplFS, "templates/*.html"))
	panel := func(who *whoVM) string { return string(w.render("card_panel", &cardPage{Key: "DEMO-3", Who: who})) }
	step := whoStep{ID: "n13", Name: "Test", Agent: "tester", When: "the change can be seen", Answer: "nothing to see"}
	who := &whoVM{Steps: []whoStep{step}, LeftOut: []whoStep{step}, Reason: "a typo", By: "ana", When: "today", Stamp: "1", CanEdit: true}
	got := panel(who)
	for _, want := range []string{"Without ", "Needed when: the change can be seen", "Answer: nothing to see", "Why: a typo", "Chosen by ana today", `action="/cards/DEMO-3/steps"`, `name="answer-n13"`} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "who-stale") {
		t.Errorf("a choice that holds is called old:\n%s", got)
	}
	who.Stale = true
	if got := panel(who); !strings.Contains(got, "The workflow changed since this choice") || !strings.Contains(got, "Earlier reason: a typo") {
		t.Errorf("a choice the workflow overtook:\n%s", got)
	}
	who.CanEdit = false
	if got := panel(who); !strings.Contains(got, "runs after all.") || strings.Contains(got, "Choose again") {
		t.Errorf("an overtaken choice with no form:\n%s", got)
	}
	who.Stale = false
	if got := panel(who); strings.Contains(got, "/steps") || !strings.Contains(got, "Why: a typo") {
		t.Errorf("a started card:\n%s", got)
	}
	if strings.Contains(panel(nil), "Who works on this card") {
		t.Error("shown on a workflow that decides no step per card")
	}
}
