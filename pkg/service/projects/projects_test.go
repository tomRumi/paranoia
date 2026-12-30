package projects_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/projects"
	svc "agent_orchestrator/pkg/service/projects"
	"agent_orchestrator/pkg/service/projects/memfake"
)

const owner = contract.ActorID(7)

var wpLike = integrations.InstalledConnector{Name: "wp-like", Verbs: []string{"manifest", "publish"}, ConfigKeys: []string{"site_url", "volatile_patterns"},
	ConfigDefaults: map[string]any{"volatile_patterns": []any{"nonce=[a-f0-9]+"}}}

type rig struct {
	t  *testing.T
	st *memfake.Store
	cn *memfake.Connectors
	s  *svc.Service
}

func newRig(t *testing.T, slugs ...string) *rig {
	st, cn := memfake.New(), &memfake.Connectors{List: []integrations.InstalledConnector{wpLike, {Name: "a-model", Provider: true}, {Name: "broken", Err: "exit 1"}}}
	for _, s := range slugs {
		st.AddProject(s)
	}
	return &rig{t, st, cn, &svc.Service{UoW: st, Connectors: cn}}
}

func form() projects.Settings {
	return projects.Settings{Goals: "  ship it  ", MaxAgents: 2, WIPLimit: 4, ReviewRounds: "3"}
}

func withConn(f projects.Settings, name string, cfg map[string]string) projects.Settings {
	f.Connector, f.Config = &projects.Pick{Name: name}, cfg
	return f
}

func (r *rig) save(slug string, f projects.Settings) error {
	return r.s.SaveSettings(context.Background(), owner, slug, f, "its settings")
}

func refusal(t *testing.T, err error, code int, has string) {
	t.Helper()
	var rf contract.Refusal
	if !errors.As(err, &rf) || rf.Code != code || !strings.Contains(rf.Text, has) {
		t.Fatalf("want a %d refusal with %q, got %v", code, has, err)
	}
}

// nothing: a refused save changed no row and left no history.
func (r *rig) nothing(slug string, before projects.Project) {
	r.t.Helper()
	if got := r.st.Project(slug); string(got.Config) != string(before.Config) || got.Goals != before.Goals || got.MaxAgents != before.MaxAgents || !projects.SameConn(got.Connector, before.Connector) {
		r.t.Errorf("the refused save changed the project: %+v", got)
	}
	if h := r.st.History(); len(h) != 0 {
		r.t.Errorf("the refused save left history: %+v", h)
	}
}

func TestSaveStoresTheSettingsAndLeavesOneHistoryRow(t *testing.T) {
	r := newRig(t, "shop")
	if err := r.save("shop", form()); err != nil {
		t.Fatal(err)
	}
	p := r.st.Project("shop")
	if p.Goals != "ship it" || p.MaxAgents != 2 || p.WIPLimit != 4 || p.ReviewRounds == nil || *p.ReviewRounds != 3 || string(p.Evidence) != `{"kind":""}` || p.Active {
		t.Fatalf("saved: %+v", p)
	}
	h := r.st.History()
	if len(h) != 1 || h[0].Action != "project.settings" || h[0].Actor != 7 || h[0].ProjectID == nil || *h[0].ProjectID != p.ID || !strings.Contains(h[0].Summary, "saved the settings of shop") {
		t.Fatalf("history: %+v", h)
	}
	if r.cn.Listed != 0 || len(r.cn.AskedOf) != 0 {
		t.Errorf("a save that changes no connector does not ask the broker")
	}
}

func TestSaveRefusesBeforeAnyWrite(t *testing.T) {
	r := newRig(t, "shop")
	before := r.st.Project("shop")
	for name, f := range map[string]projects.Settings{
		"max agents": {MaxAgents: 0, WIPLimit: 1}, "wip": {MaxAgents: 1, WIPLimit: 0}, "rounds zero": {MaxAgents: 1, WIPLimit: 1, ReviewRounds: "0"}, "rounds word": {MaxAgents: 1, WIPLimit: 1, ReviewRounds: "many"},
	} {
		refusal(t, r.save("shop", f), 422, "at least 1")
		r.nothing("shop", before)
		_ = name
	}
	// an empty or unknown slug is no project: it is never read as "every project"
	for _, slug := range []string{"", "nope"} {
		refusal(t, r.save(slug, form()), 404, "There is no project")
		r.nothing("shop", before)
	}
	refusal(t, r.s.SaveSettings(context.Background(), 0, "shop", form(), "its settings"), 400, "needs the actor")
	refusal(t, r.s.SaveSettings(context.Background(), owner, "shop", form(), " "), 400, "where it comes from")
	r.nothing("shop", before)
}

func TestEvidenceKindIsHeldToWhatTheProductCanJudge(t *testing.T) {
	r := newRig(t, "shop")
	f := form()
	f.EvidenceKind = "cli"
	refusal(t, r.save("shop", f), 422, "not one the product can judge")
	f.EvidenceKind = "web"
	refusal(t, r.save("shop", f), 422, "needs the address of the site")
	f.EvidenceURL, f.EvidencePages = "https://x.example.test", "/a\n\n /b "
	if err := r.save("shop", f); err != nil {
		t.Fatal(err)
	}
	if got := string(r.st.Project("shop").Evidence); got != `{"kind":"web","pages":["/a","/b"],"url":"https://x.example.test"}` {
		t.Errorf("evidence: %s", got)
	}
}

// The fence: a connector's config holds settings, never a path or a command. The service is called directly, as the deputy-owner will call it.
func TestConnectorConfigFenceHoldsForAnyCaller(t *testing.T) {
	r := newRig(t, "shop")
	before := r.st.Project("shop")
	r.st.SetProject(projects.Project{ID: before.ID, Slug: "shop", MaxAgents: 3, WIPLimit: 5, Connector: ptr("wp-like"), Config: []byte(`{"site_url":"https://x.example.test"}`), Evidence: []byte(`{}`)})
	before = r.st.Project("shop")
	for _, v := range []string{"/etc/passwd", "../x", "./run.sh", "~/x", "a; rm -rf x", "$(id)", "a|b", "`id`", "file:///etc/passwd", "-rf", "a/../b", "https://x.example.test/../y"} {
		refusal(t, r.save("shop", withConn(form(), "wp-like", map[string]string{"site_url": v})), 422, "looks like a path or a command")
		r.nothing("shop", before)
	}
	for _, f := range []map[string]string{{"site_url": "/etc/passwd"}, {"volatile_patterns": `["ok","/etc/x"]`}, {"volatile_patterns": `[{"a":"$(id)"}]`}} {
		refusal(t, r.save("shop", withConn(form(), "wp-like", f)), 422, "looks like a path or a command")
		r.nothing("shop", before)
	}
	refusal(t, r.save("shop", withConn(form(), "wp-like", map[string]string{"command": "x"})), 422, `does not declare the config key "command"`)
	refusal(t, r.save("shop", withConn(form(), "wp-like", map[string]string{"timeout_seconds": "0"})), 422, "whole number of seconds")
	refusal(t, r.save("shop", withConn(form(), "wp-like", map[string]string{"secrets": "lower=x"})), 422, "A secret line is")
	r.nothing("shop", before)
}

func ptr(s string) *string { return &s }

func TestSecretsMustBeThisProjectsOwnTools(t *testing.T) {
	r := newRig(t, "shop", "other")
	r.st.AddSecret("shop-user", "projects/shop/wp", "tool")
	r.st.AddSecret("other-user", "projects/other/wp", "tool")
	r.st.AddSecret("shop2-user", "projects/shop-two/wp", "tool") // a slug that only starts like this one
	r.st.AddSecret("shop-key", "projects/shop/key", "provider_key")
	r.st.AddSecret("shared-user", "shared/wp", "tool")
	r.st.SetProject(projects.Project{ID: 1, Slug: "shop", MaxAgents: 3, WIPLimit: 5, Connector: ptr("wp-like"), Config: []byte(`{}`), Evidence: []byte(`{}`)})
	before := r.st.Project("shop")
	for secret, want := range map[string]string{
		"other-user":  "is not this project's",
		"shop2-user":  "is not this project's",
		"shared-user": "is not this project's",
		"shop-key":    "a connector takes a tool credential",
		"missing":     "there is no secret named",
	} {
		refusal(t, r.save("shop", withConn(form(), "wp-like", map[string]string{"secrets": "SITE_USER=" + secret})), 422, want)
		r.nothing("shop", before)
	}
	if err := r.save("shop", withConn(form(), "wp-like", map[string]string{"secrets": "SITE_USER=shop-user"})); err != nil {
		t.Fatal(err)
	}
	if got := string(r.st.Project("shop").Config); got != `{"secrets":{"SITE_USER":"shop-user"}}` {
		t.Errorf("config: %s", got)
	}
}

func TestPickingAConnectorStartsItsConfigEmptyAndSaysSo(t *testing.T) {
	r := newRig(t, "shop")
	r.st.SetProject(projects.Project{ID: 1, Slug: "shop", MaxAgents: 3, WIPLimit: 5, Connector: ptr("old"), Config: []byte(`{"site_url":"https://old.example.test"}`), Evidence: []byte(`{}`)})
	// what the page posted belongs to the old connector: it is not read, so not even a fenced value in it is refused
	if err := r.save("shop", withConn(form(), "wp-like", map[string]string{"site_url": "/etc/passwd"})); err != nil {
		t.Fatal(err)
	}
	p := r.st.Project("shop")
	if p.Connector == nil || *p.Connector != "wp-like" || string(p.Config) != `{}` {
		t.Fatalf("saved: %+v %s", p, p.Config)
	}
	h := r.st.History()
	if len(h) != 2 || h[0].Action != "project.connector" || h[0].Summary != "the connector of shop is now wp-like (was old)" ||
		!strings.Contains(string(h[0].Before), "old.example.test") || !strings.Contains(string(h[0].After), `"connector":"wp-like"`) || h[1].Action != "project.settings" {
		t.Fatalf("history: %+v", h)
	}
	// none: the connector and its config are cleared
	if err := r.save("shop", withConn(form(), "", nil)); err != nil || r.st.Project("shop").Connector != nil {
		t.Fatalf("none: %v %+v", err, r.st.Project("shop"))
	}
}

// A2.7: a project on a code host has its connector from the host: the page does not show the box, and the service refuses a form that carries it, leaving the stored config as it was.
func TestAProjectOnACodeHostRefusesAConnectorOrConfigChange(t *testing.T) {
	r := newRig(t, "shop")
	r.st.SetProject(projects.Project{ID: 1, Slug: "shop", MaxAgents: 3, WIPLimit: 5, Connector: ptr("wp-like"), Config: []byte(`{"site_url":"https://x.example.test"}`), Evidence: []byte(`{}`), OnCodeHost: true})
	before := r.st.Project("shop")
	refusal(t, r.save("shop", withConn(form(), "", nil)), 409, "built from its code host")
	r.nothing("shop", before)
	refusal(t, r.save("shop", withConn(form(), "wp-like", map[string]string{"site_url": "https://y.example.test"})), 409, "built from its code host")
	r.nothing("shop", before)
	f := form() // the rendered page does not carry the connector box: the other settings still save
	f.Goals = "new goals"
	if err := r.save("shop", f); err != nil || r.st.Project("shop").Goals != "new goals" || string(r.st.Project("shop").Config) != string(before.Config) {
		t.Fatalf("a save without the connector box: %v %+v", err, r.st.Project("shop"))
	}
}

func TestOnlyAnInstalledConnectorCanBePicked(t *testing.T) {
	r := newRig(t, "shop")
	before := r.st.Project("shop")
	refusal(t, r.save("shop", withConn(form(), "ghost", nil)), 422, "No connector \"ghost\" is installed")
	refusal(t, r.save("shop", withConn(form(), "a-model", nil)), 422, "model provider module")
	refusal(t, r.save("shop", withConn(form(), "broken", nil)), 409, "did not answer its manifest: exit 1")
	r.cn.Err = errors.New("down")
	refusal(t, r.save("shop", withConn(form(), "wp-like", nil)), 503, "did not list the installed connectors: down")
	r.cn.Err = projects.ErrNoBroker
	refusal(t, r.save("shop", withConn(form(), "wp-like", nil)), 409, "no broker")
	r.s.Connectors = nil
	refusal(t, r.save("shop", withConn(form(), "wp-like", nil)), 409, "no broker")
	r.nothing("shop", before)
	// a form without the connector section leaves the connector alone, whatever the broker says
	if err := r.save("shop", form()); err != nil {
		t.Fatal(err)
	}
}

func TestAConnectorChangedWhileTheBrokerAnsweredIsRefused(t *testing.T) {
	r := newRig(t, "shop")
	r.cn.Hook = func() { // another save lands while the broker lists the connectors
		p := r.st.Project("shop")
		p.Connector, p.Config = ptr("other"), []byte(`{"x":1}`)
		r.st.SetProject(p)
	}
	refusal(t, r.save("shop", withConn(form(), "wp-like", nil)), 409, "changed while you were editing")
	if p := r.st.Project("shop"); *p.Connector != "other" || p.Goals != "" || len(r.st.History()) != 0 {
		t.Errorf("the refused save wrote: %+v", p)
	}
}

func TestAnUneditedConfigAsksNoBroker(t *testing.T) {
	r := newRig(t, "shop")
	r.st.SetProject(projects.Project{ID: 1, Slug: "shop", MaxAgents: 3, WIPLimit: 5, Connector: ptr("wp-like"), Active: true, Config: []byte(`{"site_url":"https://x.example.test"}`), Goals: "g", Evidence: []byte(`{}`)})
	f := withConn(form(), "wp-like", map[string]string{"site_url": "https://x.example.test", "volatile_patterns": ""})
	f.Active = true
	if err := r.save("shop", f); err != nil {
		t.Fatal(err)
	}
	if r.cn.Listed != 0 || len(r.cn.AskedOf) != 0 || len(r.st.History()) != 1 {
		t.Errorf("listed %d asked %v history %d", r.cn.Listed, r.cn.AskedOf, len(r.st.History()))
	}
}

func TestATurnOnIsCheckedAgainstTheWorkflowBeforeItIsSaved(t *testing.T) {
	r := newRig(t, "shop")
	r.st.Gaps = []projects.Gap{{Text: "Pick an image", Href: "/environments"}}
	f := form()
	f.Active = true
	err := r.save("shop", f)
	var un projects.Unready
	if !errors.As(err, &un) || un.Code != 422 || !strings.Contains(un.Text, "cannot be turned on yet") || len(un.Fixes) != 1 || un.Fixes[0].Href != "/environments" {
		t.Fatalf("refusal: %v", err)
	}
	if p := r.st.Project("shop"); p.Active || p.Goals != "" || len(r.st.History()) != 0 || len(r.st.Switched()) != 0 {
		t.Errorf("a refused turn-on left rows: %+v %+v", p, r.st.History())
	}
	r.st.Gaps = nil
	if err := r.save("shop", f); err != nil {
		t.Fatal(err)
	}
	if p := r.st.Project("shop"); !p.Active || len(r.st.Switched()) != 1 || r.st.Switched()[0] != "shop from its settings" {
		t.Errorf("turned on: %+v %v", p, r.st.Switched())
	}
	if len(r.st.History()) != 2 { // the switch-on row and the settings row
		t.Errorf("history: %+v", r.st.History())
	}
}

func TestARunningProjectWithoutGoalsIsCheckedAndOneWithGoalsIsNot(t *testing.T) {
	r := newRig(t, "shop")
	r.st.SetProject(projects.Project{ID: 1, Slug: "shop", MaxAgents: 3, WIPLimit: 5, Active: true, Goals: "g", Evidence: []byte(`{}`)})
	r.st.Gaps = []projects.Gap{{Text: "no goals", Href: "/g"}}
	f := form()
	f.Active = true
	if err := r.save("shop", f); err != nil {
		t.Fatalf("a running project with goals is not checked again: %v", err)
	}
	f.Goals = " "
	var un projects.Unready
	if err := r.save("shop", f); !errors.As(err, &un) {
		t.Fatalf("a running project saved with no goals is checked: %v", err)
	}
	if len(r.cn.AskedOf) != 1 {
		t.Errorf("the connector was asked once, for the check: %v", r.cn.AskedOf)
	}
}

func TestUnticksAStopsARunningProject(t *testing.T) {
	r := newRig(t, "shop")
	r.st.SetProject(projects.Project{ID: 1, Slug: "shop", MaxAgents: 3, WIPLimit: 5, Active: true, Goals: "g", Evidence: []byte(`{}`)})
	if err := r.save("shop", form()); err != nil || r.st.Project("shop").Active {
		t.Fatalf("stopped: %v %+v", err, r.st.Project("shop"))
	}
}

func TestPageIsReadOnlyAndRefusesAnUnknownProject(t *testing.T) {
	r := newRig(t, "shop")
	if err := r.save("shop", form()); err != nil {
		t.Fatal(err)
	}
	p, vs, err := r.s.Page(context.Background(), "shop")
	if err != nil || p.Slug != "shop" || len(vs) != 1 {
		t.Fatalf("page: %+v %v %v", p, vs, err)
	}
	_, _, err = r.s.Page(context.Background(), "")
	refusal(t, err, 404, "There is no project")
	if err := r.st.Read().Projects().Save(context.Background(), p, 1); !errors.Is(err, integrations.ErrReadOnly) {
		t.Errorf("a write outside a unit: %v", err)
	}
}

// "Not declared" chosen in the settings is a decision the seed's refill must see: {"kind":""}, not the {} of a project that never had one (pkg/seed seedProject).
func TestNotDeclaredIsStoredAsADecision(t *testing.T) {
	r := newRig(t, "shop")
	if err := r.save("shop", form()); err != nil {
		t.Fatal(err)
	}
	if got := string(r.st.Project("shop").Evidence); got != `{"kind":""}` {
		t.Fatalf("not declared: %s", got)
	}
}

func TestSharedListsAreKeptOneALine(t *testing.T) {
	r := newRig(t, "shop")
	f := form()
	for _, bad := range []string{"/etc/passwd", "docs/[", strings.Repeat("a", 10001)} {
		f.SharedPlaces = &bad
		refusal(t, r.save("shop", f), 422, "Shared lists and documents")
	}
	list := " ci/features.yaml \r\n\r\ndocs/\r\n*.md\r\n"
	f.SharedPlaces = &list
	if err := r.save("shop", f); err != nil {
		t.Fatal(err)
	}
	if err := r.save("shop", form()); err != nil { // a form without the field leaves it
		t.Fatal(err)
	}
	if got := r.st.Project("shop").SharedPlaces; got != "ci/features.yaml\ndocs/\n*.md" {
		t.Fatalf("kept: %q", got)
	}
}
