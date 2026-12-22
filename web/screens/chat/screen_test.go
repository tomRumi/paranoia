package chat

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"agent_orchestrator/web/core"
)

func screenPost(c *C, u *core.User, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/settings/deputy/screen", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	c.screenSave(w, r, u)
	return w
}

// The Deputy-owner page has a Screen section: the scorer, the threshold and the provider, saved by the owner only; "none" is offered and says what it means.
func TestTheScreenSettingsAreOnThePageAndSavedByTheOwnerOnly(t *testing.T) {
	c, st := delegationScreen()
	st.AddBearerProvider("openrouter")
	owner, member := &core.User{ID: 7, Login: "owner", Role: "owner"}, &core.User{ID: 8, Login: "m", Role: "member"}

	vm := SettingVM{CanEdit: true, Screen: c.screenVM(t.Context())}
	page := string(c.render("settings", vm))
	// clef with no provider scores nothing: the state is a warning that says why, never the green pill
	if !strings.Contains(page, `spill warn" id="screen-state">clef, no provider`) {
		t.Errorf("clef with no provider is not shown as a warning:\n%s", page)
	}
	for _, want := range []string{`id="screen-row"`, `action="/settings/deputy/screen"`, `name="backend"`, `value="clef" selected`, `value="none"`, `name="threshold"`, `value="0.5"`, `name="provider"`, `<option value="openrouter"`, "shown as unscreened"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if w := screenPost(c, member, url.Values{"backend": {"clef"}, "threshold": {"0.4"}, "provider": {"openrouter"}}); w.Code != http.StatusForbidden || st.Row("screen_backend") != "" {
		t.Fatalf("member: %d %q", w.Code, st.Row("screen_backend"))
	}
	if w := screenPost(c, owner, url.Values{"backend": {"clef"}, "threshold": {"2"}, "provider": {"openrouter"}}); w.Code != 422 || st.Row("screen_backend") != "" {
		t.Fatalf("bad threshold: %d %q", w.Code, st.Row("screen_backend"))
	}
	if w := screenPost(c, owner, url.Values{"backend": {"clef"}, "threshold": {"0.4"}, "provider": {"openrouter"}}); w.Code != http.StatusSeeOther || st.Row("screen_threshold") != "0.4" || st.Row("screen_provider") != `"openrouter"` {
		t.Fatalf("owner: %d %q", w.Code, st.Row("screen_threshold"))
	}
	if p := string(c.render("settings", SettingVM{CanEdit: true, Screen: c.screenVM(t.Context())})); !strings.Contains(p, `value="0.4"`) || !strings.Contains(p, `value="openrouter" selected`) || !strings.Contains(p, `spill ok" id="screen-state">clef<`) {
		t.Errorf("the saved values are not shown:\n%s", p)
	}
	if p := string(c.render("settings", SettingVM{Screen: c.screenVM(t.Context())})); strings.Contains(p, `action="/settings/deputy/screen"`) {
		t.Error("a member is offered the form")
	}
}
