package work

import (
	"html/template"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/web/core"
)

// R46 item 3: the card's panel shows the time in its stage, its flow time and the time in each stage it went through (visits counted); a card with no history shows no Time box.
func TestTheCardPanelShowsTimeInStageAndFlowTime(t *testing.T) {
	w := &W{}
	w.tpl = template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))
	page := string(w.render("card_panel", &cardPage{Key: "DEMO-3", InStage: "QA for 12 min", Flow: "2 h 10 min so far (placed, not Done yet)",
		Stays: []stayVM{{Name: "Build", Took: "1 h 40 min", Visits: 2}, {Name: "QA", Took: "12 min", Visits: 1, Now: true}}}))
	for _, want := range []string{`id="card-time"`, `id="time-in-stage">QA for 12 min`, `id="flow-time">2 h 10 min so far`, `data-stay="Build"`, "2 visits", `data-stay="QA"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the panel lacks %s:\n%s", want, page)
		}
	}
	if s := string(w.render("card_panel", &cardPage{Key: "DEMO-4"})); strings.Contains(s, `id="card-time"`) {
		t.Errorf("a card with no history shows a Time box")
	}
	for d, want := range map[time.Duration]string{40 * time.Second: "40 s", 12 * time.Minute: "12 min", 130 * time.Minute: "2 h 10 min", 76 * time.Hour: "3 d 4 h"} {
		if got := span(d); got != want {
			t.Errorf("span(%v) = %q, want %q", d, got, want)
		}
	}
}
