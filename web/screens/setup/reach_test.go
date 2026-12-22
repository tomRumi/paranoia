package setup_test

import (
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
	_, page := s.get(boss, "/agents/engineer/config")
	if !strings.Contains(page, "Four switches only the owner sets") || strings.Contains(page, `id="reach-form" style=`) || strings.Contains(page, "Three switches") {
		t.Error("the reach card does not say four switches, or its form carries an inline style")
	}
	for _, want := range []string{`id="reach"`, `name="open_web"`, `name="accept_token_exposure"`, `name="no_tool_servers"`, `name="browser"`, "can read it and send it out", `id="save-reach"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the Config page lacks %q", want)
		}
	}
	if _, g := s.get(guest, "/agents/engineer/config"); strings.Contains(g, `id="save-reach"`) {
		t.Error("a member is offered the reach save")
	}
	if code, body := s.post(boss, "/agents/engineer/reach", form("accept_token_exposure")); code != 422 || !strings.Contains(body, "needs open web") || versions() != before {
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
	cfg := url.Values{"provider": {"anthropic-max"}, "model": {"claude-sonnet-5-5"}, "harness": {"claude"}, "effort": {"low"}}
	if code, body := s.post(boss, "/agents/engineer/config", cfg); code != 303 {
		t.Fatalf("a Config save: %d %s", code, body)
	}
	if !cur("open_web") || !cur("accept_token_exposure") {
		t.Error("a Config save changed the switches")
	}
	if code, _ := s.post(boss, "/agents/engineer/reach", form("open_web", "accept_token_exposure", "no_tool_servers", "browser")); code != 422 {
		t.Errorf("the same switches again: %d, want a refusal that nothing changed", code)
	}
	if code, _ := s.post(boss, "/agents/engineer/reach", form()); code != 303 || cur("open_web") || cur("accept_token_exposure") {
		t.Error("the owner could not switch them off")
	}
}
