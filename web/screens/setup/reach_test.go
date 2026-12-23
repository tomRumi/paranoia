package setup_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

// Slice 10: the reach of an agent (open web access, accepting the token exposure, no tool servers) is set on the agent's Config page, as a save of its own, by the owner only. The exposure
// switch is shown with a plain warning; every save is a version and a history row under the owner's name; a Config save keeps the switches; a member is refused and nothing is written.
func TestTheOwnerSetsAnAgentsReachAndNobodyElseCan(t *testing.T) {
	s := newSite(t)
	boss, guest := s.client("boss"), s.client("guest")
	form := func(on ...string) url.Values {
		v := url.Values{"open_web": {"off"}, "accept_token_exposure": {"off"}, "no_tool_servers": {"off"}, "browser": {"off"}}
		for _, k := range on {
			v.Add(k, "on")
		}
		return v
	}
	versions := func() int {
		return s.count(`SELECT max(v.version) FROM ao.agent_versions v JOIN ao.agents a ON a.id=v.agent_id WHERE a.name='engineer'`)
	}
	before := versions()
	code, body := s.post(guest, "/agents/engineer/reach", form("open_web"))
	if code != 403 || !strings.Contains(body, "Only the owner") || versions() != before {
		t.Fatalf("a member was not refused: %d %s", code, body)
	}
	cfg := url.Values{"provider": {"anthropic-max"}, "model": {"claude-sonnet-5-5"}, "harness": {"claude"}, "effort": {"low"}}
	if code, body := s.post(boss, "/agents/engineer/config", cfg); code != 303 { // a subscription sign-in: the provider whose token is in the container
		t.Fatalf("a Config save: %d %s", code, body)
	}
	before = versions()
	_, page := s.get(boss, "/agents/engineer/config")
	if !strings.Contains(page, "Only the owner sets these") || strings.Contains(page, `id="reach-form" style=`) {
		t.Error("the reach card does not say who sets the switches, or its form carries an inline style")
	}
	exposed := func() bool {
		_, list := s.get(boss, "/agents")
		return strings.Contains(list, "data-exposed")
	}
	if exposed() {
		t.Error("the list marks an agent before anyone accepted")
	}
	for _, want := range []string{`id="reach"`, `name="open_web"`, `name="accept_token_exposure"`, `name="no_tool_servers"`, `name="browser"`, "could make it send that sign-in out", `id="save-reach"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the Config page lacks %q", want)
		}
	}
	if _, g := s.get(guest, "/agents/engineer/config"); strings.Contains(g, `id="save-reach"`) {
		t.Error("a member is offered the reach save")
	}
	if code, body := s.post(boss, "/agents/engineer/reach", form("accept_token_exposure")); code != 422 || !strings.Contains(body, "Nothing changed") || versions() != before {
		t.Fatalf("the exposure without open web: %d %s", code, body)
	}
	if code, body := s.post(boss, "/agents/engineer/reach", form("open_web", "accept_token_exposure", "browser")); code != 422 || !strings.Contains(body, "no tool servers") || versions() != before {
		t.Fatalf("the exposure for an agent with tool servers (the 9A rule): %d %s", code, body)
	}
	if code, body := s.post(boss, "/agents/engineer/reach", form("open_web", "accept_token_exposure", "no_tool_servers", "browser")); code != 303 {
		t.Fatalf("the owner's save: %d %s", code, body)
	}
	cur := func(col string) bool {
		return s.count(`SELECT count(*) FROM ao.agents a JOIN ao.agent_versions v ON v.id=a.current_version_id WHERE a.name='engineer' AND v.`+col) == 1
	}
	if !cur("open_web") || !cur("accept_token_exposure") || !cur("no_tool_servers") || !cur("browser") || versions() != before+1 {
		t.Fatalf("saved web %v exposure %v tools %v, version %d", cur("open_web"), cur("accept_token_exposure"), cur("no_tool_servers"), versions())
	}
	if s.count(`SELECT count(*) FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.action='agent.reach' AND a.name='boss' AND h.summary LIKE '%accepts that its token is exposed%'`) != 1 {
		t.Error("the save left no history row under the owner's name that says the exposure was accepted")
	}
	_, page = s.get(boss, "/agents/engineer/config")
	if !strings.Contains(page, `name="open_web" value="on" checked`) || !strings.Contains(page, `name="accept_token_exposure" value="on" checked`) {
		t.Errorf("the page does not show the saved switches:\n%s", page)
	}
	if !exposed() {
		t.Error("the Agents list does not mark the agent whose exposure is accepted")
	}
	if code, body := s.post(boss, "/agents/engineer/config", cfg); code != 303 {
		t.Fatalf("a Config save: %d %s", code, body)
	}
	if !cur("open_web") || !cur("accept_token_exposure") {
		t.Error("a Config save changed the switches")
	}
	if code, _ := s.post(boss, "/agents/engineer/reach", form("open_web", "accept_token_exposure", "no_tool_servers", "browser")); code != 422 {
		t.Errorf("the same switches again: %d, want a refusal that nothing changed", code)
	}
	if code, body := s.post(boss, "/agents/engineer/reach", form("accept_token_exposure", "no_tool_servers", "browser")); code != 303 || cur("open_web") || cur("accept_token_exposure") || exposed() {
		t.Fatalf("open web off with the hidden box still ticked: %d %s", code, body)
	}
	keyed := url.Values{"provider": {"openrouter"}, "model": {s.model("openrouter")}, "harness": {"pi"}, "effort": {"low"}}
	if code, body := s.post(boss, "/agents/engineer/config", keyed); code != 303 {
		t.Fatalf("a move to a key provider: %d %s", code, body)
	}
	if _, page := s.get(boss, "/agents/engineer/config"); strings.Contains(page, `name="accept_token_exposure"`) || !strings.Contains(page, `name="open_web"`) {
		t.Error("the box is offered for a provider whose key the broker holds")
	}
	if code, body := s.post(boss, "/agents/engineer/reach", form("open_web", "no_tool_servers")); code != 303 {
		t.Fatalf("open web for a keyed provider: %d %s", code, body)
	}
	if code, _ := s.post(boss, "/agents/engineer/reach", form()); code != 303 || cur("open_web") || cur("accept_token_exposure") {
		t.Error("the owner could not switch them off")
	}
}

func (s *site) model(provider string) (id string) {
	s.t.Helper()
	if err := s.pool.QueryRow(context.Background(), `SELECT m.model FROM ao.provider_models m JOIN ao.providers p ON p.id=m.provider_id WHERE p.name=$1 AND m.enabled ORDER BY m.model LIMIT 1`, provider).Scan(&id); err != nil {
		s.t.Fatal(err)
	}
	return id
}

// The two views of an agent are tabs of one page, and a list of models holds the newest of each family plus the one the agent is set to.
func TestAnAgentsPageHasTwoTabsAndListsOnlyNewestModels(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	for path, on := range map[string]string{"/agents/engineer/config": "Settings", "/agents/engineer/instructions": "Instructions"} {
		_, page := s.get(boss, path)
		for _, want := range []string{`href="/agents/engineer/config"`, `href="/agents/engineer/instructions"`, `aria-current="page">` + on + `<`, `<h1 class="h4 m-0">engineer</h1>`, "data-current"} {
			if !strings.Contains(page, want) {
				t.Errorf("%s lacks %q", path, want)
			}
		}
	}
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO ao.provider_models(provider_id,model) SELECT id,'claude-opus-5-10' FROM ao.providers WHERE name='anthropic-max'`); err != nil {
		t.Fatal(err)
	}
	save := func(model, sub string) {
		cfg := url.Values{"provider": {"anthropic-max"}, "model": {model}, "subagent_model": {sub}, "harness": {"claude"}, "effort": {"low"}}
		if code, body := s.post(boss, "/agents/engineer/config", cfg); code != 303 {
			t.Fatalf("a Config save: %d %s", code, body)
		}
	}
	const older = `<option value="claude-opus-5-5" selected>claude-opus-5-5 (older)</option>`
	save("claude-opus-5-5", "")
	_, page := s.get(boss, "/agents/engineer/config")
	if !strings.Contains(page, older) || strings.Count(page, `value="claude-opus-5-5"`) != 1 { // the model held, and not offered to the subagent
		t.Errorf("the held older model:\n%s", page)
	}
	// the other provider and back: the list is read again and still holds it
	if _, m := s.get(boss, "/agents/engineer/config/models?provider=anthropic-max&model=&subagent_model=&harness=claude"); !strings.Contains(m, "claude-opus-5-5 (older)") {
		t.Errorf("after switching back the held model is gone: %s", m)
	}
	save("claude-opus-5-10", "claude-opus-5-5")
	_, page = s.get(boss, "/agents/engineer/config")
	if !strings.Contains(page, older) || strings.Count(page, `value="claude-opus-5-5"`) != 1 {
		t.Errorf("the held older subagent model:\n%s", page)
	}
	save("claude-opus-5-10", "")
	if _, page = s.get(boss, "/agents/engineer/config"); strings.Contains(page, `value="claude-opus-5-5"`) {
		t.Error("an older version nobody holds is offered")
	}
}
