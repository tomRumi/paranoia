package chat

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	dom "agent_orchestrator/pkg/domain/schedules"
	svc "agent_orchestrator/pkg/service/schedules"
	"agent_orchestrator/pkg/service/schedules/memfake"
	"agent_orchestrator/web/core"
)

var (
	schedOwner  = &core.User{ID: 7, Login: "owner", Role: "owner"}
	schedMember = &core.User{ID: 8, Login: "m", Role: "member"}
	schedNow    = time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC)
)

func schedScreen() (*C, *memfake.Store) {
	st := memfake.New()
	return &C{Deps: Deps{Schedules: &svc.Service{UoW: st, Now: func() time.Time { return schedNow }}}, tpl: Templates()}, st
}

func schedPost(c *C, h func(http.ResponseWriter, *http.Request, *core.User), u *core.User, id string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/settings/deputy/schedules", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if id != "" {
		r.SetPathValue("id", id)
	}
	w := httptest.NewRecorder()
	h(w, r, u)
	return w
}

var newForm = url.Values{"name": {"Weekly updates"}, "prompt": {"Check for image and harness updates."}, "spec": {"weekly on monday at 07:00"}, "on": {"1"}}

// The owner adds, changes, switches and removes a schedule; each is the service's one write with one history row under the owner's id. A member is refused every one, and nothing is written.
func TestOnlyTheOwnerChangesTheSchedules(t *testing.T) {
	c, st := schedScreen()
	handlers := map[string]func(http.ResponseWriter, *http.Request, *core.User){"create": c.scheduleCreate, "update": c.scheduleUpdate, "switch": c.scheduleSwitch, "remove": c.scheduleRemove}
	for name, h := range handlers {
		if w := schedPost(c, h, schedMember, "1", newForm); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Only the owner") {
			t.Errorf("%s by a member: %d %q", name, w.Code, w.Body.String())
		}
	}
	if len(st.All()) != 0 || len(st.History()) != 0 {
		t.Fatalf("a member's refused requests wrote: %+v %+v", st.All(), st.History())
	}
	if w := schedPost(c, c.scheduleCreate, schedOwner, "", newForm); w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/settings/deputy") {
		t.Fatalf("create: %d %q", w.Code, w.Body.String())
	}
	got := st.All()
	if len(got) != 1 || got[0].Spec != "weekly on monday at 07:00" || !got[0].Enabled || got[0].CreatedBy != 7 {
		t.Fatalf("%+v", got)
	}
	id := "1"
	upd := url.Values{"name": {"Weekly updates"}, "prompt": {"Changed."}, "spec": {"daily at 06:30"}}
	if w := schedPost(c, c.scheduleUpdate, schedOwner, id, upd); w.Code != http.StatusSeeOther {
		t.Fatalf("update: %d %q", w.Code, w.Body.String())
	}
	if g := st.All()[0]; g.Prompt != "Changed." || g.Spec != "daily at 06:30" || g.Enabled { // an unchecked box is off
		t.Errorf("%+v", g)
	}
	if w := schedPost(c, c.scheduleSwitch, schedOwner, id, url.Values{"on": {"1"}}); w.Code != http.StatusSeeOther || !st.All()[0].Enabled {
		t.Errorf("switch on: %d", w.Code)
	}
	if w := schedPost(c, c.scheduleRemove, schedOwner, id, nil); w.Code != http.StatusSeeOther || len(st.All()) != 0 {
		t.Errorf("remove: %d", w.Code)
	}
	var acts []string
	for _, h := range st.History() {
		if h.Actor != 7 {
			t.Errorf("history under actor %d", h.Actor)
		}
		acts = append(acts, h.Action)
	}
	if strings.Join(acts, ",") != "schedules.create,schedules.update,schedules.enable,schedules.remove" {
		t.Errorf("history %v", acts)
	}
}

func TestARefusedScheduleSaysWhyAndWritesNothing(t *testing.T) {
	c, st := schedScreen()
	bad := url.Values{"name": {"x"}, "prompt": {"y"}, "spec": {"every now and then"}, "on": {"1"}}
	w := schedPost(c, c.scheduleCreate, schedOwner, "", bad)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "daily at HH:MM") {
		t.Errorf("%d %q", w.Code, w.Body.String())
	}
	if w := schedPost(c, c.scheduleUpdate, schedOwner, "x", newForm); w.Code != 404 {
		t.Errorf("a bad id: %d", w.Code)
	}
	if len(st.All()) != 0 || len(st.History()) != 0 {
		t.Error("a refusal wrote")
	}
}

// The list: name, the schedule in UTC with the next run in UTC and on the owner's clock, the last outcome with its links, the switch; the forms only for the owner.
func TestTheListShowsEachScheduleWithItsTimesAndLastOutcome(t *testing.T) {
	c, st := schedScreen()
	svcs := c.Schedules
	svcs.Create(t.Context(), 7, dom.Input{Name: "Weekly updates", Prompt: "Check.", Spec: "weekly on monday at 07:00", Enabled: true})
	svcs.Create(t.Context(), 7, dom.Input{Name: "Security review", Prompt: "Review.", Spec: "daily at 06:30"})
	// the last outcome of the first (what the loop writes), through the memfake's committed state
	st.SetLast(1, dom.Failed, "The turn ended failed: no model.", 55, 12, 2)
	vm := SettingVM{CanEdit: true, Schedules: c.schedulesVM(t.Context(), true)}
	page := string(c.render("settings", vm))
	for _, want := range []string{
		`id="schedules"`, "Weekly updates", "weekly on monday at 07:00", "2026-12-14 07:00 UTC", "2026-12-14 08:00 CET", // 18:00 UTC on 12 Dec is a Saturday
		`href="/chat/deputy-owner/12"`, `href="/runs/55"`, "failed", "The turn ended failed: no model.", "2 in a row",
		`action="/settings/deputy/schedules"`, `action="/settings/deputy/schedules/1/switch"`, `action="/settings/deputy/schedules/1/remove"`, `action="/settings/deputy/schedules/1"`,
		"Security review", "Off", "daily at HH:MM",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	// the page is 48rem wide: six columns of a table crushed the Task and Last run columns to ~100 px, so each task is a block of its own
	if i := strings.Index(page, `id="schedules"`); i < 0 || strings.Contains(page[i:], "<table") || strings.Count(page[i:], `data-schedule="`) != 2 {
		t.Error("the schedules are a table again, or a task has no block")
	}
	vm.CanEdit, vm.Schedules = false, c.schedulesVM(t.Context(), false)
	if p := string(c.render("settings", vm)); strings.Contains(p, `action="/settings/deputy/schedules`) || !strings.Contains(p, "Weekly updates") {
		t.Error("a member is offered the forms, or cannot see the list")
	}
}

func TestAnEmptyListSaysHowToStartOne(t *testing.T) {
	c, _ := schedScreen()
	page := string(c.render("settings", SettingVM{CanEdit: true, Schedules: c.schedulesVM(t.Context(), true)}))
	if !strings.Contains(page, "No scheduled tasks yet") || !strings.Contains(page, `id="schedule-add"`) {
		t.Errorf("%s", page)
	}
}
