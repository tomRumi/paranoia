package chat

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"agent_orchestrator/web/core"
)

func postAfter(c *C, u *core.User, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/settings/deputy/after-research", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	c.afterResearchSave(w, r, u)
	return w
}

// Slice 10C: the Deputy-owner page has one "allowed after research without confirmation" switch per held class and one for tool servers with a login, each off by default, with the button
// for the owner only; backlog triage has none (it is free after research).
func TestTheDeputyPageDrawsTheSwitchesAfterResearch(t *testing.T) {
	c, _ := delegationScreen()
	vm := SettingVM{CanEdit: true, AfterResearch: c.afterResearch(t.Context())}
	if len(vm.AfterResearch) != 12 {
		t.Fatalf("%d switches", len(vm.AfterResearch))
	}
	page := string(c.render("settings", vm))
	for _, k := range []string{"setup", "integrations", "agents", "environments", "schedules", "updates", "toolservers"} {
		for _, want := range []string{`data-after="` + k + `"`, `id="after-` + k + `-state">Off<`, `id="after-` + k + `"`} {
			if !strings.Contains(page, want) {
				t.Errorf("the page lacks %s", want)
			}
		}
	}
	for _, want := range []string{`id="after-research"`, `action="/settings/deputy/after-research"`, "Allowed after research without confirmation", "Do it", "New session", "Backlog triage"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	row := page[strings.Index(page, `data-after="schedules"`):]
	if row = row[:strings.Index(row, "</tr>")]; !strings.Contains(row, "A schedule made in a research-marked turn runs later unmarked") {
		t.Errorf("the schedules switch does not say a schedule made in a marked turn runs later unmarked: %s", row)
	}
	if strings.Contains(page, `data-after="cards"`) {
		t.Error("backlog triage, free after research, has a switch")
	}
	vm.AfterResearch[2].On = true
	shot(t, "deputy-after-research", `<div class="main" style="flex:1;min-height:0;overflow:auto">`+string(c.render("settings", vm))+`</div>`)
	vm.CanEdit = false
	if p := string(c.render("settings", vm)); strings.Contains(p, `action="/settings/deputy/after-research"`) {
		t.Error("a member is offered the switches after research")
	}
}

// The owner turns a switch on and off with a history row; a member, a free class and a name that is none are refused and write nothing.
func TestOnlyTheOwnerSavesASwitchAfterResearch(t *testing.T) {
	c, st := delegationScreen()
	owner, member := &core.User{ID: 7, Login: "owner", Role: "owner"}, &core.User{ID: 8, Login: "m", Role: "member"}
	if w := postAfter(c, owner, url.Values{"name": {"toolservers"}, "on": {"1"}}); w.Code != http.StatusSeeOther || st.Row("deputy_after_research_toolservers") != "true" {
		t.Fatalf("owner: %d row %q", w.Code, st.Row("deputy_after_research_toolservers"))
	}
	if h := st.History(); len(h) != 1 || h[0].Actor != 7 || h[0].Action != "settings.deputy_after_research" {
		t.Errorf("history %+v", h)
	}
	n := len(st.History())
	for name, tc := range map[string]struct {
		u    *core.User
		form url.Values
		code int
	}{"member": {member, url.Values{"name": {"setup"}, "on": {"1"}}, 403}, "free class": {owner, url.Values{"name": {"cards"}, "on": {"1"}}, 400}, "none": {owner, url.Values{"on": {"1"}}, 400}} {
		if w := postAfter(c, tc.u, tc.form); w.Code != tc.code {
			t.Errorf("%s: %d, want %d", name, w.Code, tc.code)
		}
	}
	if st.Row("deputy_after_research_setup") != "" || st.Row("deputy_after_research_cards") != "" || len(st.History()) != n {
		t.Error("a refused save wrote something")
	}
}
