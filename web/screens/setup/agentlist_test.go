package setup_test

import (
	"context"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// The Agents menu item is the agents' own page: a table of the agents and their config, and none of the Setup boxes (owner, production 2.1.4: "everything that used to be under
// Environments moved under Agents").
func TestAgentsIsItsOwnPageNotTheSetupPage(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	code, page := s.get(boss, "/agents")
	if code != 200 {
		t.Fatalf("GET /agents: %d", code)
	}
	for _, gone := range []string{`id="setup-envs"`, `id="setup-mcp"`, `id="setup-providers"`, `id="setup-harnesses"`, `id="setup-projects"`, `id="setup-integrations"`} {
		if strings.Contains(page, gone) {
			t.Errorf("the Agents page carries a Setup box: %s", gone)
		}
	}
	for _, want := range []string{`data-page="agents"`, `<table class="table`, `data-agent="engineer"`, `href="/agents/engineer/config"`, `href="/agents/common"`, `href="/agents/new"`, "New agent"} {
		if !strings.Contains(page, want) {
			t.Errorf("the Agents page lacks %q", want)
		}
	}
	row := regexp.MustCompile(`(?s)<tr[^>]*data-agent="engineer".*?</tr>`).FindString(page)
	var prov, model, harness string
	s.pool.QueryRow(context.Background(), `SELECT pr.name, av.model, av.harness_name FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id JOIN ao.providers pr ON pr.id=av.provider_id WHERE a.name='engineer'`).Scan(&prov, &model, &harness)
	for _, want := range []string{prov + " / " + model, harness, ">v1<"} {
		if !strings.Contains(row, want) {
			t.Errorf("the engineer's row lacks %q: %s", want, row)
		}
	}
	// the row opens the agent; its Instructions are reached from the agent's page, not from the list
	if !strings.Contains(row, `data-go="/agents/engineer/config"`) || strings.Contains(page, `/instructions"`) {
		t.Errorf("the engineer's row does not open the agent, or the list still links Instructions: %s", row)
	}
	h1, crumbs := title(page)
	if !strings.HasPrefix(h1, "Agents") || !strings.HasPrefix(crumbs, "Agents") {
		t.Errorf("title %q crumbs %q", h1, crumbs)
	}
	// only the unarchived agents are listed
	s.pool.Exec(context.Background(), `UPDATE ao.agents SET archived_at=now() WHERE name='tester'`)
	if _, page = s.get(boss, "/agents"); strings.Contains(page, `data-agent="tester"`) {
		t.Errorf("an archived agent is listed")
	}
	// the Setup page keeps its overview
	if _, page = s.get(boss, "/setup"); !strings.Contains(page, `id="setup-envs"`) || !strings.Contains(page, `id="setup-mcp"`) {
		t.Errorf("/setup lost its overview")
	}
	// a member sees the list but has no way to create
	_, page = s.get(s.client("guest"), "/agents")
	if !strings.Contains(page, `data-agent="engineer"`) || strings.Contains(page, `href="/agents/new"`) {
		t.Errorf("a member's list: create link %v", strings.Contains(page, `href="/agents/new"`))
	}
}

func (s *site) modelOf(provider string) (model string) {
	s.pool.QueryRow(context.Background(), `SELECT pm.model FROM ao.provider_models pm JOIN ao.providers p ON p.id=pm.provider_id WHERE p.name=$1 AND pm.enabled ORDER BY pm.model LIMIT 1`, provider).Scan(&model)
	return
}

func TestTheNewAgentFormOffersWhatCreateAccepts(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	code, page := s.get(boss, "/agents/new")
	if code != 200 {
		t.Fatalf("GET /agents/new: %d", code)
	}
	for _, want := range []string{`data-page="agent-new"`, `name="name"`, `name="role_summary"`, `name="move_role"`, `name="copy_of"`, `name="provider"`, `id="model"`, `name="harness"`, `name="instructions"`,
		`action="/agents/new"`, `>Copy of engineer<`, `value="openrouter"`, s.modelOf("anthropic-max")} {
		if !strings.Contains(page, want) {
			t.Errorf("the form lacks %q", want)
		}
	}
	if code, _ = s.get(s.client("guest"), "/agents/new"); code != 403 {
		t.Errorf("a member opens the form: %d", code)
	}
	// the model list follows the provider: the partial the provider select asks for
	_, part := s.get(boss, "/agents/new/models?provider=anthropic-max")
	if !strings.Contains(part, "claude-haiku-4-5") || strings.Contains(part, "cohere/north-mini-code:free") || !strings.Contains(part, `<option value="claude" selected>`) {
		t.Errorf("the models partial for anthropic-max: %s", part)
	}
}

func TestACreatePostMakesTheAgentBlankOrAsACopy(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	ctx := context.Background()
	blank := url.Values{"name": {"doc-writer"}, "role_summary": {"Writes docs"}, "move_role": {""}, "copy_of": {""}, "provider": {"openrouter"}, "model": {s.modelOf("openrouter")}, "harness": {"pi"}, "instructions": {"Write the docs."}}
	code, body := s.post(boss, "/agents/new", blank)
	if code != 303 {
		t.Fatalf("create: %d %s", code, body)
	}
	var prov, model, harness, ins, summary string
	var ver int
	s.pool.QueryRow(ctx, `SELECT pr.name, av.model, av.harness_name, av.instructions_md, a.role_summary, av.version FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id JOIN ao.providers pr ON pr.id=av.provider_id WHERE a.name='doc-writer'`).Scan(&prov, &model, &harness, &ins, &summary, &ver)
	if prov != "openrouter" || harness != "pi" || ins != "Write the docs." || summary != "Writes docs" || ver != 1 {
		t.Fatalf("created %s %s %s %q %q v%d", prov, model, harness, ins, summary, ver)
	}
	if n := s.count(`SELECT count(*) FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.action='agent.created' AND a.name='boss'`); n != 1 {
		t.Errorf("history rows by the acting user: %d", n)
	}
	if _, page := s.get(boss, "/agents"); !strings.Contains(page, `data-agent="doc-writer"`) {
		t.Errorf("the new agent is not listed")
	}
	// a copy
	cp := url.Values{"name": {"engineer-two"}, "role_summary": {"A second builder"}, "copy_of": {"engineer"}}
	if code, body = s.post(boss, "/agents/new", cp); code != 303 {
		t.Fatalf("copy: %d %s", code, body)
	}
	var same int
	s.pool.QueryRow(ctx, `SELECT count(*) FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id, ao.agents b JOIN ao.agent_versions bv ON bv.id=b.current_version_id
		WHERE a.name='engineer-two' AND b.name='engineer' AND av.instructions_md=bv.instructions_md AND av.model=bv.model AND av.harness_name=bv.harness_name AND av.skills=bv.skills AND av.permissions=bv.permissions`).Scan(&same)
	if same != 1 {
		t.Errorf("the copy is not the engineer's current version")
	}
	// refusals come back in words on the form with what was typed, and write nothing
	before := s.count(`SELECT count(*) FROM ao.agents`)
	for _, c := range []struct {
		edit  func(url.Values)
		words string
	}{
		{func(v url.Values) { v.Set("name", "engineer") }, "already an agent"},
		{func(v url.Values) { v.Set("name", "Bad Name") }, "lower-case"},
		{func(v url.Values) { v.Set("name", "deputy-owner") }, "already an agent"},
		{func(v url.Values) { v.Set("model", "not-a-model") }, "no enabled model"},
		{func(v url.Values) { v.Set("name", "x1"); v.Set("copy_of", "nobody") }, "There is no agent"},
	} {
		v := url.Values{}
		for k, x := range blank {
			v[k] = x
		}
		v.Set("name", "refused-one")
		c.edit(v)
		code, body := s.post(boss, "/agents/new", v)
		want := 422
		if c.words == "There is no agent" {
			want = 404 // the service's own refusal of a source that is gone
		}
		if code != want || !strings.Contains(body, c.words) || !strings.Contains(body, `name="instructions"`) || !strings.Contains(body, "Write the docs.") {
			t.Errorf("%v: %d %s", c.words, code, body)
		}
	}
	if s.count(`SELECT count(*) FROM ao.agents`) != before {
		t.Errorf("a refused create wrote an agent")
	}
	// an archived agent keeps its name
	s.pool.Exec(ctx, `UPDATE ao.agents SET archived_at=now() WHERE name='doc-writer'`)
	if code, body = s.post(boss, "/agents/new", blank); code != 422 || !strings.Contains(body, "archived") {
		t.Errorf("an archived name: %d %s", code, body)
	}
	if code, _ = s.post(s.client("guest"), "/agents/new", blank); code != 403 {
		t.Errorf("a member creates: %d", code)
	}
}

// The menu item Defaults for new projects opens the template environment's page, Resources → Defaults; the old address answers 308 to it, so an old link works.
func TestEnvironmentsRedirectsToTheDefaultsPage(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	resp, err := boss.Get(s.srv.URL + "/environments")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 308 || resp.Header.Get("Location") != "/integrations/defaults" {
		t.Errorf("GET /environments: %d to %q, want 308 to /integrations/defaults", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, page := s.get(boss, "/integrations/defaults"); !strings.Contains(page, `data-nav="environments"`) || !strings.Contains(page, `href="/integrations/defaults"`) {
		t.Errorf("the menu does not open the defaults page")
	}
	_, page := s.get(boss, "/setup")
	if strings.Contains(page, `href="/environments#setup-envs"`) || strings.Contains(page, `href="/agents#setup-agents"`) {
		t.Errorf("the menu still points into the Setup page")
	}
}
