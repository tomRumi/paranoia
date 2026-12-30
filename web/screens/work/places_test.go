package work

import (
	"html/template"
	"strings"
	"testing"
)

// PAR-298: a waiting card names the cards and files it waits for; only the owner gets the button, which sends back the cards it showed.
func TestAWaitingCardSaysForWhichAndOnlyTheOwnerCanStartIt(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(funcs()).ParseFS(tplFS, "templates/*.html"))
	page := func(p *placesVM) string {
		return string(w.render("card_page", &cardPage{Key: "JR-3", Placement: 2, Places: p}))
	}
	p := &placesVM{Waiting: []placesWait{{Card: "JR-1", Files: []string{"a.go", "b.go"}}}, After: "JR-1", Can: true}
	s := page(p)
	for _, want := range []string{`Waits for <a href="/card/JR-1">JR-1</a>`, "a.go", "b.go", `action="/cards/JR-3/start-anyway"`, `name="after" value="JR-1"`, `name="placement" value="2"`, `id="places-start"`} {
		if !strings.Contains(s, want) {
			t.Errorf("the page lacks %q:\n%s", want, s)
		}
	}
	p.Can = false
	if s := page(p); strings.Contains(s, "start-anyway") || !strings.Contains(s, "Only the owner can start it anyway") {
		t.Errorf("another viewer:\n%s", s)
	}
	if s := page(&placesVM{Notes: []string{"not known before building"}}); !strings.Contains(s, "not known before building") || strings.Contains(s, "places-wait") {
		t.Errorf("a note alone:\n%s", s)
	}
}
