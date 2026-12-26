package setup_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

// A name Paranoia does not know, added by hand on a subscription provider, can be saved on an agent; "Latest Opus" is offered with the model it is now, saved as a setting, and listed with it.
func TestAnAgentTakesATypedModelAndLatestOfAFamily(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	if _, err := s.pool.Exec(context.Background(), `INSERT INTO ao.provider_models(provider_id,model) SELECT id,m FROM ao.providers, unnest(ARRAY['claude-opus-5-6','claude-opus-5-10']) m WHERE name='anthropic-max'`); err != nil {
		t.Fatal(err)
	}
	form := func(model string) url.Values {
		return url.Values{"provider": {"anthropic-max"}, "model": {model}, "harness": {"claude"}, "effort": {"low"}, "max_turns": {"40"}, "max_output_tokens": {"4096"}}
	}
	saved := func() (model, family string) {
		s.pool.QueryRow(context.Background(), `SELECT av.model, coalesce(av.model_family,'') FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name='engineer'`).Scan(&model, &family)
		return
	}
	if code, body := s.post(boss, "/agents/engineer/config", form("claude-opus-5-6")); code != 303 {
		t.Fatalf("save a typed model: %d %s", code, body)
	}
	if m, f := saved(); m != "claude-opus-5-6" || f != "" {
		t.Fatalf("saved %q %q", m, f)
	}
	_, page := s.get(boss, "/agents/engineer/config/models?provider=anthropic-max")
	if !strings.Contains(page, `value="latest:opus"`) || !strings.Contains(page, "Latest Opus (now claude-opus-5-10)") {
		t.Fatalf("latest is not offered:\n%s", page)
	}
	if code, body := s.post(boss, "/agents/engineer/config", form("latest:opus")); code != 303 {
		t.Fatalf("save latest: %d %s", code, body)
	}
	if m, f := saved(); m != "claude-opus-5-10" || f != "opus" {
		t.Fatalf("saved %q %q", m, f)
	}
	if _, page = s.get(boss, "/agents/engineer/config"); !strings.Contains(page, `value="latest:opus" selected`) {
		t.Fatalf("the form does not show the saved setting:\n%s", page)
	}
	if _, page = s.get(boss, "/agents/engineer/config/models?provider=anthropic-max&model=latest:titan"); strings.Contains(page, "latest:titan") {
		t.Fatalf("a Latest picked on another provider is carried over to one with no such model:\n%s", page)
	}
	if _, page = s.get(boss, "/agents"); !strings.Contains(page, "claude-opus-5-10 (Latest Opus)") {
		t.Fatalf("the agent list:\n%s", page)
	}
	if code, body := s.post(boss, "/agents/engineer/config", form("latest:titan")); code != 422 {
		t.Fatalf("a family with no model: %d %s", code, body)
	}
}
