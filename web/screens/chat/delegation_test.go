package chat

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	stsvc "agent_orchestrator/pkg/service/settings"
	"agent_orchestrator/pkg/service/settings/memfake"
	"agent_orchestrator/web/core"
)

func delegationScreen() (*C, *memfake.Store) {
	st := memfake.New()
	return &C{Deps: Deps{Settings: &stsvc.Service{UoW: st}}, tpl: Templates()}, st
}

func post(c *C, u *core.User, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/settings/deputy/delegation", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	c.delegationSave(w, r, u)
	return w
}

// The page shows one switch per class, off by default, with the button for the owner only.
func TestTheDeputyPageDrawsOneSwitchPerClass(t *testing.T) {
	c, _ := delegationScreen()
	vm := SettingVM{CanEdit: true, Delegation: c.delegation(t.Context())}
	if len(vm.Delegation) != 12 {
		t.Fatalf("%d classes", len(vm.Delegation))
	}
	page := string(c.render("settings", vm))
	for _, k := range []string{"workflows", "agents", "environments", "projects", "limits", "integrations", "resume", "never_alone", "cards", "setup", "updates", "schedules"} {
		for _, want := range []string{`data-class="` + k + `"`, `id="delegate-` + k + `"`, `id="delegate-` + k + `-state">Off<`, `name="class" value="` + k + `"`} {
			if !strings.Contains(page, want) {
				t.Errorf("the page lacks %s", want)
			}
		}
	}
	if !strings.Contains(page, `action="/settings/deputy/delegation"`) || !strings.Contains(page, "Off: the deputy-owner may not save, restore") {
		t.Errorf("the switch form or its words are missing:\n%s", page)
	}
	vm.CanEdit = false
	if p := string(c.render("settings", vm)); strings.Contains(p, "delegate-limits\"") || strings.Contains(p, `action="/settings/deputy/delegation"`) {
		t.Error("a member is offered the switches")
	}
}

// The owner turns a class on and off; the service writes the row and the history row under the owner's id; a member, an unknown class and a missing class are refused and write nothing.
func TestOnlyTheOwnerSavesASwitch(t *testing.T) {
	c, st := delegationScreen()
	owner, member := &core.User{ID: 7, Login: "owner", Role: "owner"}, &core.User{ID: 8, Login: "m", Role: "member"}
	if w := post(c, owner, url.Values{"class": {"limits"}, "on": {"1"}}); w.Code != http.StatusSeeOther || st.Row("deputy_may_limits") != "true" {
		t.Fatalf("owner: %d row %q", w.Code, st.Row("deputy_may_limits"))
	}
	if h := st.History(); len(h) != 1 || h[0].Actor != 7 || h[0].Action != "settings.deputy_may" {
		t.Errorf("history %+v", h)
	}
	if on := c.delegation(t.Context()); !on[4].On || on[0].On {
		t.Errorf("page state %+v", on)
	}
	if w := post(c, owner, url.Values{"class": {"limits"}, "on": {"0"}}); w.Code != http.StatusSeeOther || st.Row("deputy_may_limits") != "false" {
		t.Errorf("turn off: %d %q", w.Code, st.Row("deputy_may_limits"))
	}
	n := len(st.History())
	for name, tc := range map[string]struct {
		u    *core.User
		form url.Values
		code int
	}{"member": {member, url.Values{"class": {"agents"}, "on": {"1"}}, 403}, "unknown class": {owner, url.Values{"class": {"deploy"}, "on": {"1"}}, 400}, "no class": {owner, url.Values{"on": {"1"}}, 400}} {
		if w := post(c, tc.u, tc.form); w.Code != tc.code {
			t.Errorf("%s: %d, want %d", name, w.Code, tc.code)
		}
	}
	if st.Row("deputy_may_agents") != "" || st.Row("deputy_may_deploy") != "" || len(st.History()) != n {
		t.Error("a refused save wrote something")
	}
}

// Each class says what it really reaches: environments include the templates and the system project's, integrations include tool servers and the credentials their sign-in names.
func TestTheSwitchesSayWhatTheyReach(t *testing.T) {
	c, _ := delegationScreen()
	page := string(c.render("settings", SettingVM{CanEdit: true, Delegation: c.delegation(t.Context())}))
	for _, want := range []string{"environment templates", "tool servers", "which credential", "never a secret"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not say %q", want)
		}
	}
}
