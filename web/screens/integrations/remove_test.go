package integrations_test

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
)

// movedAgents is the agents service as a Remove sees it, recording what it was asked to write.
type movedAgents struct {
	mu    sync.Mutex
	moved []string
	move  func(agent, provider, model string) // writes the agent's next version on the model, as the agents service does
}

func (m *movedAgents) MoveModel(ctx context.Context, _ int64, agent string, _, to svc.ModelRef) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.moved = append(m.moved, agent+" -> "+to.Provider+"/"+to.Model)
	m.move(agent, to.Provider, to.Model)
	return nil
}

func (m *movedAgents) DropSkills(context.Context, int64, string, string) error { return nil }

// The Remove dialog (GET /integrations/remove): what holds the object, each with its page; a picker for the replacement a holder needs; the button off until one is picked. Posting
// without the pick shows the dialog again with the refusal; with it, the agents move, the provider goes, and the answer is the list it goes back to.
func TestTheRemoveDialogShowsWhatHoldsAProviderAndMovesItsAgents(t *testing.T) {
	s := newProvSite(t)
	c := s.login(t, "boss")
	s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"claude"}, "key": {maxToken}}, true)
	s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"fake-provider"}, "auth": {"none"}}, true)
	s.send(t, c, "POST", "/integrations/providers/fake-provider/models/add", url.Values{"model": {"fake-model"}}, true)
	s.agentOn("engineer", "claude-max", "claude-opus-5-5")
	if code, _, _ := s.send(t, s.login(t, "guest"), "GET", removePathQuery("provider", "claude-max"), nil, true); code != 403 {
		t.Fatalf("a member opens the dialog: %d", code)
	}
	code, body, _ := s.send(t, c, "GET", removePathQuery("provider", "claude-max"), nil, true)
	for _, want := range []string{`id="remove-form"`, `<a href="/agents/engineer/config">agent engineer</a>`, "needs a replacement", `name="replace_model"`, `<option value="fake-provider/fake-model">`, `id="remove-go" disabled>`} {
		if !strings.Contains(body, want) {
			t.Fatalf("the dialog lacks %q (%d):\n%s", want, code, body)
		}
	}
	if strings.Contains(body, "data-blocked") || !strings.Contains(body, `data-need="model"`) || !strings.Contains(body, `data-need-kind="model"`) { // a pick still to come is no block: the page's script turns the button on at the pick
		t.Fatalf("a holder that needs a pick blocks the dialog for good:\n%s", body)
	}
	if strings.Contains(body, `value="claude-max/`) {
		t.Fatalf("the provider being removed is offered as its own replacement:\n%s", body)
	}
	form := url.Values{"kind": {"provider"}, "name": {"claude-max"}}
	code, body, _ = s.send(t, c, "POST", "/integrations/remove", form, true)
	if code != 409 || !strings.Contains(body, `id="remove-refusal"`) || !strings.Contains(body, "needs another model") {
		t.Fatalf("no pick: %d %s", code, body)
	}
	if _, ok := s.provider(t, "claude-max"); !ok || len(s.mv.moved) != 0 {
		t.Fatal("a refused Remove changed something")
	}
	form.Set("replace_model", "fake-provider/fake-model")
	if code, _, loc := s.send(t, c, "POST", "/integrations/remove", form, true); code != 303 || loc != "/integrations/providers?done=removed" {
		t.Fatalf("remove with the pick: %d %s", code, loc)
	}
	if _, ok := s.provider(t, "claude-max"); ok {
		t.Fatal("not removed")
	}
	if len(s.mv.moved) != 1 || s.mv.moved[0] != "engineer -> fake-provider/fake-model" {
		t.Fatalf("the agent was not moved: %v", s.mv.moved)
	}
	if code, _, _ := s.send(t, c, "GET", removePathQuery("nosuch", "x"), nil, true); code != 404 {
		t.Fatalf("a kind that is not there: %d", code)
	}
}

// The tool server's page offers the dialog on its Remove button (the page keeps the button and its id), and a server nothing holds says so and removes at once.
func TestTheRemoveButtonOpensTheDialog(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.send(t, boss, "POST", "/integrations/tools", url.Values{"new": {"1"}, "name": {"notes"}, "transport": {"http"}, "url": {"http://127.0.0.1:8321/mcp"}, "sign_in": {"none"}}, true)
	page := s.get(t, boss, "/integrations/tools/notes")
	if !strings.Contains(page, `id="t-remove" data-remove-dialog="/integrations/remove?kind=tool_server&name=notes"`) {
		t.Fatalf("the button does not open the dialog:\n%s", page)
	}
	_, body, _ := s.send(t, boss, "GET", removePathQuery("tool_server", "notes"), nil, true)
	if !strings.Contains(body, `id="remove-nothing"`) || strings.Contains(body, "disabled") || !strings.Contains(body, ">Remove</button>") {
		t.Fatalf("a free server:\n%s", body)
	}
	if code, _, loc := s.send(t, boss, "POST", "/integrations/remove", url.Values{"kind": {"tool_server"}, "name": {"notes"}}, true); code != 303 || loc != "/integrations/tools?done=removed" {
		t.Fatalf("remove: %d %s", code, loc)
	}
}

// The credential's dialog says its value is destroyed in the vault, every version, for good (the confirm it replaced said so).
func TestTheCredentialDialogWarnsThatTheValueIsDestroyed(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.send(t, boss, "POST", "/integrations/credentials", url.Values{"name": {"tok"}, "scope": {"demo"}, "class": {"tool"}, "field_1": {"value"}, "value_1": {"x"}}, true)
	_, body, _ := s.send(t, boss, "GET", removePathQuery("credential", "projects/demo/tok/value"), nil, true)
	if !strings.Contains(body, `id="remove-warn"`) || !strings.Contains(body, "destroyed in the vault, every version, for good") || strings.Contains(body, "data-blocked") {
		t.Fatalf("the credential dialog:\n%s", body)
	}
	if page := s.get(t, boss, "/integrations/credentials"); strings.Contains(page, "data-confirm=") {
		t.Fatal("a stale confirm text is still on the page")
	}
}

// A project's target has the same dialog: it names the target as <project>/<target>, says its own server goes with it, and answers with the project's Targets tab; the Tool servers list marks the
// server "Target of <project>", and a Remove of that server releases the target.
func TestTheRemoveDialogOfATargetAndTheToolServersBadge(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	tg := &svc.Targets{UoW: s.uow, Servers: &svc.ToolServers{UoW: s.uow, Checker: s.chk, Never: never{"www.real-site.example"}}}
	for _, n := range []string{"preview", "live"} {
		if _, err := tg.Add(context.Background(), 1, "demo", domain.TargetSave{Name: n, MayChange: n == "preview", Server: domain.ToolServer{URL: "https://" + n + ".example.org/mcp", Auth: domain.ToolAuth{Kind: domain.SignInNone}}}); err != nil {
			t.Fatal(err)
		}
	}
	list := s.get(t, boss, "/integrations/tools")
	if r := row(list, "demo_preview"); !strings.Contains(r, `data-target-of="demo">Target of demo<`) || !strings.Contains(r, "Only demo") {
		t.Fatalf("the badge on the list:\n%s", r)
	}
	_, body, _ := s.send(t, boss, "GET", removePathQuery("target", "demo/preview"), nil, true)
	if !strings.Contains(body, `id="remove-title">Remove the target demo/preview<`) || !strings.Contains(body, "Its own MCP server goes with it") || !strings.Contains(body, `id="remove-nothing"`) || strings.Contains(body, "disabled") {
		t.Fatalf("the target's dialog:\n%s", body)
	}
	if code, _, loc := s.send(t, boss, "POST", "/integrations/remove", url.Values{"kind": {"target"}, "name": {"demo/preview"}}, true); code != 303 || loc != "/projects/demo/targets?done=removed" {
		t.Fatalf("remove: %d %s", code, loc)
	}
	if l, _ := tg.List(context.Background(), "demo"); len(l) != 1 || l[0].Name != "live" {
		t.Fatalf("targets after: %+v", l)
	}
	// the server's own dialog lists the target as a holder that is released
	_, body, _ = s.send(t, boss, "GET", removePathQuery("tool_server", "demo_live"), nil, true)
	if !strings.Contains(body, "target live of project demo") || !strings.Contains(body, "will be released") {
		t.Fatalf("the server's dialog:\n%s", body)
	}
	if code, _, _ := s.send(t, boss, "POST", "/integrations/remove", url.Values{"kind": {"tool_server"}, "name": {"demo_live"}}, true); code != 303 {
		t.Fatalf("remove the server: %d", code)
	}
	if l, _ := tg.List(context.Background(), "demo"); len(l) != 0 {
		t.Fatalf("the target stayed: %+v", l)
	}
	if code, _, _ := s.send(t, s.login(t, "guest"), "GET", removePathQuery("target", "demo/live"), nil, true); code != 403 {
		t.Fatalf("a member opens the dialog: %d", code)
	}
}

func removePathQuery(kind, name string) string {
	return "/integrations/remove?kind=" + url.QueryEscape(kind) + "&name=" + url.QueryEscape(name)
}

// The credential's dialog is titled with its name, not the vault path of its row; once removed, the list says "Removed NAME." in the page's notice bar, the way the page confirms an add.
func TestTheCredentialDialogNamesItAndTheListConfirmsTheRemove(t *testing.T) {
	s := newSite(t)
	boss := s.login(t, "boss")
	s.send(t, boss, "POST", "/integrations/credentials", url.Values{"name": {"tok"}, "scope": {"demo"}, "class": {"tool"}, "field_1": {"value"}, "value_1": {"x"}}, true)
	_, body, _ := s.send(t, boss, "GET", removePathQuery("credential", "projects/demo/tok/value"), nil, true)
	if !strings.Contains(body, `id="remove-title">Remove the credential tok<`) {
		t.Fatalf("the dialog title:\n%s", body)
	}
	code, _, loc := s.send(t, boss, "POST", "/integrations/remove", url.Values{"kind": {"credential"}, "name": {"projects/demo/tok/value"}}, true)
	if code != 303 {
		t.Fatalf("remove: %d %s", code, loc)
	}
	if page := s.get(t, boss, loc); !strings.Contains(page, `id="cred-done"><div class="grow">Removed tok.<`) {
		t.Fatalf("the list after the remove (%s):\n%.1500s", loc, page)
	}
}
