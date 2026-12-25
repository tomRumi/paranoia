package integrations_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	realbroker "agent_orchestrator/pkg/broker"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/secrets"
	"agent_orchestrator/pkg/seed"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/integrations"
)

// broker is the broker as the providers service sees it: the installed modules (the shipped manifests' shape) and their verbs, answered as the modules answer them.
type broker struct {
	mu    sync.Mutex
	calls []string
	fail  *domain.CheckAnswer // when set, the module's check answers it
}

var modules = []domain.ProviderModule{
	{Name: "claude", Manifest: domain.ProviderManifest{Profile: "provider", Title: "Claude (Anthropic)", Wire: "anthropic", DefaultBaseURL: "https://api.anthropic.com", Verbs: []string{"manifest", "check", "models", "model_info"},
		EgressHosts: []string{"api.anthropic.com"}, Harnesses: []string{"claude"}, Docs: "Claude through the Claude CLI.",
		Models: []domain.ModelSpec{{ID: "claude-opus-5-5", ContextTokens: 1000000, MaxOutputTokens: 128000, Vision: true}},
		Auth: []domain.AuthOption{
			{Kind: domain.AuthAnthropicOAuth, Label: "Claude subscription (Max) token", VaultField: "oauth_token", Default: true, AgentCanRead: true, Proxy: "never", Check: "format", Pattern: "^sk-an" + "t-oat01-",
				HowTo: "On a computer where you are signed in to Claude Code, run `claude setup-token` and paste the token it prints."},
			{Kind: domain.AuthAnthropicKey, Label: "Anthropic API key (billed per token)", VaultField: "api_key", AgentCanRead: true, Proxy: "possible", Check: "call", HowTo: "console.anthropic.com"},
		}}},
	{Name: "fake-provider", Manifest: domain.ProviderManifest{Profile: "provider", Title: "Fake provider (tests)", Wire: "openai", DefaultBaseURL: domain.TestBaseURL, Verbs: []string{"manifest", "check", "models", "model_info"}, Test: true,
		Models: []domain.ModelSpec{{ID: "fake-model"}}, Harnesses: []string{"fake"},
		Auth: []domain.AuthOption{{Kind: domain.AuthNone, Label: "No key", Default: true, Proxy: "never", Check: "none"}}}},
}

func (b *broker) ProviderModules(context.Context) ([]domain.ProviderModule, error) {
	return modules, nil
}

func (b *broker) ProviderCall(_ context.Context, provider, verb string, in map[string]any) ([]byte, error) {
	b.mu.Lock()
	b.calls = append(b.calls, provider+" "+verb)
	b.mu.Unlock()
	switch verb {
	case "check":
		if b.fail != nil {
			return json.Marshal(*b.fail)
		}
		return json.Marshal(domain.CheckAnswer{OK: true, Text: "The token has the form of a Claude subscription token."})
	case "models":
		return json.Marshal(domain.ModelsAnswer{Models: []domain.ModelSpec{{ID: "claude-opus-5-5", ContextTokens: 1000000, MaxOutputTokens: 128000, Vision: true}, {ID: "claude-haiku-5-5", ContextTokens: 1000000, MaxOutputTokens: 128000}}, Text: "Known models: the module's built-in list."})
	case "model_info":
		if in["model"] == "claude-haiku-5-5" {
			return json.Marshal(domain.ModelInfoAnswer{ContextTokens: 1000000, MaxOutputTokens: 128000})
		}
		return json.Marshal(domain.ModelInfoAnswer{Problem: "not one of the module's known models"})
	}
	return nil, errors.New("no such verb")
}

type provSite struct {
	*site
	b       *broker
	box     *signInBox
	mv      *movedAgents
	setting func(key, raw string)
	agentOn func(agent, provider, model string)                    // an agent version on the provider's model (it keeps the provider)
	run     func(key, provider string, no int) int64               // a run on the provider (the database must be seeded)
	end     func(run int64, status string, exit int, at time.Time) // the run ends
	harness func(name, version, auth string, proven bool)          // a current harness version
	provs   *svc.Providers
	signins *svc.SignIns
	rows    func() string                                 // every row of the database, as text
	admin   func(vault *secrets.Client) *realbroker.Admin // the real broker's admin socket on this database
}

func newProvSite(t *testing.T) *provSite { return newProvSiteOpt(t, false) }

// newProvSiteOpt is newProvSite, with the seed applied first when seeded (a run needs the seeded agents and workflow).
func newProvSiteOpt(t *testing.T, seeded bool) *provSite {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if seeded {
		if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
			t.Fatal(err)
		}
	}
	hash, _ := core.HashPassword(pw)
	boss := dbtest.User(t, ctx, pool, "boss", "owner", hash)
	dbtest.User(t, ctx, pool, "guest", "member", hash)
	dbtest.Setting(t, ctx, pool, "egress_never_hosts", `[]`)
	dbtest.Setting(t, ctx, pool, "allow_unattended_oauth", `false`)
	if !seeded { // the seed brings its own harness rows
		dbtest.Harness(t, ctx, pool, "claude", "2.1.311", `["anthropic_oauth","anthropic_key"]`, true)
		dbtest.Harness(t, ctx, pool, "fake", "1", `["none"]`, true)
	}
	srv := core.New(pool, 1)
	v := &vault{vals: map[string][]string{}}
	uow := store.UnitOfWork{DB: pool}
	b := &broker{}
	creds := &svc.Credentials{UoW: uow, Vault: v, GlobalMount: "agent_orchestrator"}
	agentOn := func(agent, provider, model string) { dbtest.AgentVersion(t, ctx, pool, agent, provider, model, boss) }
	mv := &movedAgents{move: agentOn}
	provs := &svc.Providers{UoW: uow, Broker: b, Vault: v, GlobalMount: "agent_orchestrator", NeverHit: ready.NeverHit, Agents: mv}
	box := &signInBox{}
	signins := &svc.SignIns{Providers: provs, Box: box}
	integrations.Register(integrations.Deps{Core: srv, Credentials: creds, Providers: provs, SignIns: signins})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &provSite{box: box, provs: provs, signins: signins,
		rows: func() string { return dbtest.EveryRow(t, ctx, pool) },
		admin: func(vault *secrets.Client) *realbroker.Admin {
			return &realbroker.Admin{B: &realbroker.Broker{Pool: pool, Vault: vault}, Writer: vault}
		}, site: &site{ts: ts, v: v, creds: creds, uow: uow}, b: b, mv: mv,
		setting: func(key, raw string) { dbtest.Setting(t, ctx, pool, key, raw) },
		agentOn: agentOn,
		run: func(key, provider string, no int) int64 {
			run, _, err := dbtest.InsertRun(ctx, pool, key, "ro", provider, no)
			if err != nil {
				t.Fatal(err)
			}
			return run
		},
		end: func(run int64, status string, exit int, at time.Time) {
			dbtest.EndRun(t, ctx, pool, run, status, exit, at)
		},
		harness: func(name, version, auth string, proven bool) {
			dbtest.Harness(t, ctx, pool, name, version, auth, proven)
		}}
}

// provider is the row as the store reads it (the page's own service reads the same); ok false when there is none.
func (s *provSite) provider(t *testing.T, name string) (domain.Provider, bool) {
	p, err := s.uow.Read().Providers().Get(context.Background(), name)
	if svc.Code(err) == 404 {
		return p, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return p, true
}

func model(p domain.Provider, id string) (domain.Model, bool) {
	for _, m := range p.Models {
		if m.ID == id {
			return m, true
		}
	}
	return domain.Model{}, false
}

const maxToken = "sk-an" + "t-oat01-NEVER-ON-A-PAGE-0123456789"

// D-7: the page lists the installed modules; the Claude form offers the Max subscription token by default with `claude setup-token`, and says plainly that the agent can read
// it and that Anthropic does not allow it to be proxied. Adding it writes the token to the vault only (never the page, the redirect or the history), checks its form, takes the
// module's known models, and the card says the key's version, the check, the harness it works with and the host its runs may reach.
func TestTheOwnerAddsClaudeWithTheMaxToken(t *testing.T) {
	s := newProvSite(t)
	c := s.login(t, "boss")
	page := s.get(t, c, "/integrations/providers")
	for _, want := range []string{`data-add-module="claude"`, `data-add-module="fake-provider"`, `href="/integrations/providers/new?module=claude"`, "Claude subscription (Max) token (default)", `data-test`} {
		if !strings.Contains(page, want) {
			t.Errorf("the list lacks %q", want)
		}
	}
	form := s.get(t, c, "/integrations/providers/new?module=claude")
	for _, want := range []string{`value="anthropic_oauth" id="auth-anthropic_oauth" checked`, "claude setup-token", "The agent can read it.", "Anthropic does not allow it to be proxied", "claude-max or claude-api", `id="p-key"`, "may reach: <span class=\"mono\">api.anthropic.com"} {
		if !strings.Contains(form, want) {
			t.Errorf("the form lacks %q", want)
		}
	}
	code, body, loc := s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"claude"}, "auth": {"anthropic_oauth"}, "name": {""}, "key": {maxToken + "\n"}}, true)
	if code != 303 || loc != "/integrations/providers/claude-max?done=added" || strings.Contains(loc+body, maxToken) {
		t.Fatalf("add: %d %s %s", code, loc, body)
	}
	if got := s.v.vals["providers/claude-max/oauth_token"]; len(got) != 1 || got[0] != maxToken {
		t.Fatalf("the vault: %v", s.v.vals)
	}
	card := s.get(t, c, loc)
	for _, want := range []string{"Claude subscription (Max) token", "set, version 1", "ok</span> The token has the form", "Works with harness: claude 2.1.311 (proven)", "may reach: <span class=\"mono\">api.anthropic.com", "1 model(s)", "allow_unattended_oauth is <b>off</b>", "Anthropic does not allow it to be proxied"} {
		if !strings.Contains(card, want) {
			t.Errorf("the card lacks %q", want)
		}
	}
	hist, _ := s.uow.Read().History().Recent(context.Background(), 50)
	for _, h := range hist {
		if strings.Contains(h.Summary+string(h.After)+string(h.Before), maxToken) {
			t.Fatalf("the token is in the history: %+v", h)
		}
	}
	if strings.Contains(card, maxToken) {
		t.Fatal("the token is on the page")
	}
	if p, _ := s.provider(t, "claude-max"); p.Module != "claude" || len(p.EgressHosts) != 1 || p.EgressHosts[0] != "api.anthropic.com" {
		t.Fatalf("the provider row does not record its module's host: %+v", p)
	}
	// a member reads, and cannot add, rotate or check
	g := s.login(t, "guest")
	if p := s.get(t, g, "/integrations/providers/claude-max"); strings.Contains(p, `id="prov-key-form"`) || strings.Contains(p, maxToken) {
		t.Fatal("a member is offered the key box")
	}
	for _, p := range []string{"/integrations/providers", "/integrations/providers/claude-max/key", "/integrations/providers/claude-max/check", "/integrations/providers/claude-max/remove"} {
		if code, _, _ := s.send(t, g, "POST", p, url.Values{"module": {"fake-provider"}, "key": {"x"}}, true); code != 403 {
			t.Errorf("a member's POST %s: %d", p, code)
		}
	}
	if code, _, _ := s.send(t, c, "POST", "/integrations/providers/claude-max/check", nil, false); code != 403 {
		t.Errorf("a POST from another site: %d", code)
	}
	// rotate: a new version, checked again; the page says the old one is kept
	if code, _, loc := s.send(t, c, "POST", "/integrations/providers/claude-max/key", url.Values{"key": {"sk-an" + "t-oat01-second"}}, true); code != 303 || !strings.HasSuffix(loc, "done=key") {
		t.Fatalf("rotate: %d %s", code, loc)
	}
	if p := s.get(t, c, "/integrations/providers/claude-max"); !strings.Contains(p, "set, version 2") || !strings.Contains(p, `href="/integrations/providers/claude-max/key"`) {
		t.Fatal("the rotation is not shown as version 2")
	}
	if k := s.get(t, c, "/integrations/providers/claude-max/key"); !strings.Contains(k, "kept as version 2") || strings.Contains(k, "sk-an"+"t-oat01") {
		t.Fatal("the key page does not say the old value is kept")
	}
}

// Acceptance step 3 (design M3 §7 PR 3b): the fake provider is added on the page, Check now answers ok, and it is a provider an agent can be saved with (enabled, with its model).
func TestTheFakeProviderIsAddedAndChecked(t *testing.T) {
	s := newProvSite(t)
	c := s.login(t, "boss")
	if p := s.get(t, c, "/integrations/providers/new?module=fake-provider"); !strings.Contains(p, "No key: nothing is handed") || !strings.Contains(p, `data-test`) {
		t.Fatal("the fake provider's form does not say it takes no key")
	}
	if code, body, loc := s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"fake-provider"}, "auth": {"none"}}, true); code != 303 || loc != "/integrations/providers/fake-provider?done=added" {
		t.Fatalf("add: %d %s %s", code, loc, body)
	}
	if code, _, loc := s.send(t, c, "POST", "/integrations/providers/fake-provider/check", nil, true); code != 303 || !strings.HasSuffix(loc, "done=checked") {
		t.Fatalf("check: %d %s", code, loc)
	}
	p := s.get(t, c, "/integrations/providers/fake-provider")
	if !strings.Contains(p, `<span class="spill ok">ok</span>`) || !strings.Contains(p, "Works with harness: fake 1 (proven)") || !strings.Contains(p, "reach no host") {
		t.Fatalf("the card after the check:\n%s", p)
	}
	if p, _ := s.provider(t, "fake-provider"); !p.Enabled || len(p.Models) != 1 || p.Models[0].ID != "fake-model" || !p.Models[0].Enabled {
		t.Fatalf("the fake provider is not an enabled provider with its model: %+v", p)
	}
}

// MUST 4 (design M3 §4.5): a module whose host is on the never list cannot be added: the module line says why (no Add button), and a POST is refused in words that name the
// module, the host and the list, with nothing written.
func TestAProviderWhoseHostIsOnTheNeverListIsRefusedAtAdd(t *testing.T) {
	s := newProvSite(t)
	s.setting("egress_never_hosts", `[".anthropic.com"]`)
	c := s.login(t, "boss")
	page := s.get(t, c, "/integrations/providers")
	if strings.Contains(page, `data-add="claude"`) || !strings.Contains(page, "The module claude needs api.anthropic.com (the never list&#39;s .anthropic.com covers it), which is on the never list") {
		t.Fatalf("the module line:\n%s", page)
	}
	code, body, _ := s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"claude"}, "auth": {"anthropic_oauth"}, "key": {maxToken}}, true)
	if code != 422 || !strings.Contains(body, "Remove it from the list or choose another provider") || strings.Contains(body, maxToken) {
		t.Fatalf("add: %d %s", code, body)
	}
	if l, _ := s.uow.Read().Providers().List(context.Background()); len(l) != 0 || len(s.v.vals) != 0 || len(s.b.calls) != 0 {
		t.Fatal("a refused add wrote or called something")
	}
}

// Remove is refused while an agent has a version on the provider, naming the agent; switching off is the way. A provider nothing uses goes, with its vault entry.
func TestRemoveIsRefusedWhileInUse(t *testing.T) {
	s := newProvSite(t)
	c := s.login(t, "boss")
	s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"claude"}, "key": {maxToken}}, true)
	s.agentOn("engineer", "claude-max", "claude-opus-5-5")
	code, body, _ := s.send(t, c, "POST", "/integrations/providers/claude-max/remove", nil, true)
	if code != 409 || !strings.Contains(body, `<a href="/agents/engineer/config">agent engineer</a>`) || !strings.Contains(body, "needs another model") {
		t.Fatalf("remove while used: %d %s", code, body)
	}
	if code, _, loc := s.send(t, c, "POST", "/integrations/providers/claude-max/enabled", url.Values{"on": {"0"}}, true); code != 303 || !strings.HasSuffix(loc, "done=disabled") {
		t.Fatalf("switch off: %d %s", code, loc)
	}
	if p, _ := s.provider(t, "claude-max"); p.Enabled {
		t.Fatal("not switched off")
	}
	s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"fake-provider"}}, true)
	if code, _, loc := s.send(t, c, "POST", "/integrations/providers/fake-provider/remove", nil, true); code != 303 || loc != "/integrations/providers?done=removed" {
		t.Fatalf("remove a free provider: %d %s", code, loc)
	}
	if _, ok := s.provider(t, "fake-provider"); ok {
		t.Fatal("not removed")
	}
}

// The models page, moved from Setup: the Max token's models are the module's known models (said on the page; the broker is asked with no key); read the list and tick; add with
// limits asked of the module, edit, switch off, and a model an agent version holds cannot be removed. A member reads only.
func TestTheModelsPageMovedHere(t *testing.T) {
	s := newProvSite(t)
	c := s.login(t, "boss")
	s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"claude"}, "key": {maxToken}}, true)
	p := s.get(t, c, "/integrations/providers/claude-max/models")
	if !strings.Contains(p, `data-model="claude-opus-5-5"`) || !strings.Contains(p, "never sends it anywhere") || !strings.Contains(p, `id="models-read"`) {
		t.Fatalf("the models page:\n%s", p)
	}
	code, body, _ := s.send(t, c, "POST", "/integrations/providers/claude-max/models/read", nil, true)
	if code != 200 || !strings.Contains(body, `data-offered="claude-haiku-5-5"`) || !strings.Contains(body, "Known models") {
		t.Fatalf("read: %d %s", code, body)
	}
	if code, _, loc := s.send(t, c, "POST", "/integrations/providers/claude-max/models/add", url.Values{"model": {"claude-haiku-5-5"}}, true); code != 303 || !strings.HasSuffix(loc, "done=models") {
		t.Fatalf("add ticked: %d %s", code, loc)
	}
	if p, _ := s.provider(t, "claude-max"); func() bool {
		m, ok := model(p, "claude-haiku-5-5")
		return !ok || m.ContextTokens != 1000000 || !m.Enabled
	}() {
		t.Fatalf("the ticked model with the module's limits: %+v", p.Models)
	}
	post := func(v url.Values) (int, string) {
		code, body, _ := s.send(t, c, "POST", "/integrations/providers/claude-max/models", v, true)
		return code, body
	}
	if code, body := post(url.Values{"action": {"add"}, "model": {"vendor/typed"}, "context_tokens": {"32000"}}); code != 303 {
		t.Fatalf("add typed: %d %s", code, body)
	}
	if code, body := post(url.Values{"action": {"add"}, "model": {"vendor/typed"}}); code != 422 || !strings.Contains(body, "already offers") {
		t.Fatalf("add twice: %d %s", code, body)
	}
	if code, _ := post(url.Values{"action": {"edit"}, "model": {"vendor/typed"}, "context_tokens": {"abc"}}); code != 422 {
		t.Fatal("a context that is not a number")
	}
	if code, body := post(url.Values{"action": {"refresh"}, "model": {"vendor/typed"}}); code != 422 || !strings.Contains(body, "known models") {
		t.Fatalf("read limits of a model the module does not know: %d %s", code, body)
	}
	if code, _ := post(url.Values{"action": {"disable"}, "model": {"vendor/typed"}}); code != 303 {
		t.Fatal("switch off")
	}
	if p, _ := s.provider(t, "claude-max"); func() bool { m, ok := model(p, "vendor/typed"); return !ok || m.Enabled || m.ContextTokens != 32000 }() {
		t.Fatalf("switched off, with the typed limit: %+v", p.Models)
	}
	if code, _ := post(url.Values{"action": {"remove"}, "model": {"vendor/typed"}}); code != 303 {
		t.Fatal("remove a free model")
	}
	g := s.login(t, "guest")
	if p := s.get(t, g, "/integrations/providers/claude-max/models"); strings.Contains(p, `id="model-add"`) {
		t.Fatal("a member is offered the add form")
	}
	if code, _, _ := s.send(t, g, "POST", "/integrations/providers/claude-max/models", url.Values{"action": {"add"}, "model": {"x"}}, true); code != 403 {
		t.Fatalf("a member's model add: %d", code)
	}
}

// b2 (real run 2): a token the provider refused in a real run (exit 11, 401) does not read "ok" on the provider's page: the page says it was refused, by whom and when, and offers Change the key.
// The form check stays what it is (the shape of the token); the refusal is what a run found out.
func TestAProviderWhoseRunWasRefusedSaysSoOnItsPage(t *testing.T) {
	s := newProvSiteOpt(t, true)
	c := s.login(t, "boss")
	if code, _, loc := s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"claude"}, "auth": {"anthropic_oauth"}, "key": {maxToken}}, true); code != 303 {
		t.Fatalf("add: %d %s", code, loc)
	}
	if p := s.get(t, c, "/integrations/providers/claude-max"); strings.Contains(p, "data-refused-run") {
		t.Fatal("a provider that no run refused says it was refused")
	}
	run := s.run("refused-1", "claude-max", 801)
	at := time.Now().UTC().Add(-time.Minute)
	s.end(run, "failed", 11, at)
	page := s.get(t, c, "/integrations/providers/claude-max")
	for _, want := range []string{"data-refused-run", "refused by claude-max at " + at.Format("2006-01-02 15:04") + " UTC", `href="/integrations/providers/claude-max/key"`, `href="/runs/` + itoa(run) + `"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
	if list := s.get(t, c, "/integrations/providers"); !strings.Contains(list, "data-refused-run") {
		t.Error("the list does not say it either")
	}
	// a later run that was not refused clears it
	s.end(run, "ok", 0, time.Now().UTC())
	if p := s.get(t, c, "/integrations/providers/claude-max"); strings.Contains(p, "data-refused-run") {
		t.Error("a run that went through still leaves the provider refused")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// The subscription provider's page says its names are Paranoia's own, not Anthropic's list; a name read with an API key can be added to it too, with its limits, and one switched off stays off.
func TestAModelReadWithAnAPIKeyReachesTheSubscriptionProvider(t *testing.T) {
	s := newProvSite(t)
	c := s.login(t, "boss")
	const note = "not a list from Anthropic"
	s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"claude"}, "key": {maxToken}}, true)
	s.send(t, c, "POST", "/integrations/providers", url.Values{"module": {"claude"}, "auth": {"anthropic_key"}, "key": {"sk-an" + "t-api-x"}}, true)
	before := s.get(t, c, "/integrations/providers/claude-max/models")
	_, after, _ := s.send(t, c, "POST", "/integrations/providers/claude-max/models/read", nil, true)
	for _, p := range []string{before, after} {
		if !strings.Contains(p, note) || strings.Contains(p, `name="also"`) {
			t.Fatalf("the subscription page:\n%s", p)
		}
	}
	api := s.get(t, c, "/integrations/providers/claude-api/models")
	_, read, _ := s.send(t, c, "POST", "/integrations/providers/claude-api/models/read", nil, true)
	if strings.Contains(api, note) || strings.Contains(read, note) || !strings.Contains(read, `name="also" value="claude-max"`) {
		t.Fatalf("the API-key page:\n%s", read)
	}
	offered := regexp.MustCompile(`data-offered="([^"]+)"`).FindStringSubmatch(read)
	if offered == nil {
		t.Fatalf("nothing offered:\n%s", read)
	}
	id := offered[1]
	add := func() {
		if code, body, _ := s.send(t, c, "POST", "/integrations/providers/claude-api/models/add", url.Values{"model": {id}, "also": {"claude-max"}}, true); code != 303 {
			t.Fatalf("add: %d %s", code, body)
		}
	}
	add()
	p, _ := s.provider(t, "claude-max")
	a, _ := s.provider(t, "claude-api")
	got, ok := model(p, id)
	want, _ := model(a, id)
	if !ok || !got.Enabled || got.ContextTokens != want.ContextTokens || got.MaxOutputTokens != want.MaxOutputTokens {
		t.Fatalf("on the subscription provider: %+v, read %+v", got, want)
	}
	s.send(t, c, "POST", "/integrations/providers/claude-max/models", url.Values{"action": {"disable"}, "model": {id}}, true)
	add()
	p, _ = s.provider(t, "claude-max")
	if got, _ := model(p, id); got.Enabled {
		t.Fatal("adding switched a model back on")
	}
}
