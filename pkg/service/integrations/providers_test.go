package integrations_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/service/integrations/memfake"
)

// fakeBroker is the broker as the providers service sees it: the installed modules and one verb of a provider's module. checkOK/checkText are the check's answer; calls
// records each call (provider verb).
type fakeBroker struct {
	modules   []domain.ProviderModule
	checkOK   bool
	checkText string
	callErr   error
	calls     []string
}

func (b *fakeBroker) ProviderModules(ctx context.Context) ([]domain.ProviderModule, error) {
	return b.modules, nil
}

func (b *fakeBroker) ProviderCall(ctx context.Context, provider, verb string, in map[string]any) ([]byte, error) {
	b.calls = append(b.calls, provider+" "+verb)
	if b.callErr != nil {
		return nil, b.callErr
	}
	switch verb {
	case "check":
		return json.Marshal(domain.CheckAnswer{OK: b.checkOK, Text: b.checkText})
	case "models":
		return json.Marshal(domain.ModelsAnswer{Models: []domain.ModelSpec{{ID: "vendor/a", ContextTokens: 1000}, {ID: "vendor/b", Vision: true}}})
	case "model_info":
		return json.Marshal(domain.ModelInfoAnswer{ContextTokens: 200000, MaxOutputTokens: 8192})
	}
	return nil, errors.New("no such verb")
}

var claudeManifest = domain.ProviderManifest{Profile: "provider", Title: "Claude (Anthropic)", Wire: "anthropic", DefaultBaseURL: "https://api.anthropic.com", Verbs: []string{"manifest", "check", "models", "model_info"},
	EgressHosts: []string{"api.anthropic.com"},
	Auth: []domain.AuthOption{
		{Kind: domain.AuthAnthropicOAuth, Label: "Claude subscription (Max) token", VaultField: "oauth_token", Default: true, Proxy: "never", Check: "format", Pattern: "^sk-an" + "t-oat01-", HowTo: "run claude setup-token"},
		{Kind: domain.AuthAnthropicKey, Label: "Anthropic API key", VaultField: "api_key", Proxy: "possible", Check: "call", HowTo: "console"},
	}}

var fakeManifest = domain.ProviderManifest{Profile: "provider", Title: "Fake provider (tests)", Wire: "openai", DefaultBaseURL: domain.TestBaseURL, Verbs: []string{"manifest", "check"}, Test: true,
	Auth: []domain.AuthOption{{Kind: domain.AuthNone, Label: "No key", Default: true, Proxy: "never", Check: "none"}}}

func newProviders(t *testing.T) (*memfake.Store, *fakeVault, *fakeBroker, *integrations.Providers) {
	s := memfake.New(1)
	v := &fakeVault{vals: map[string][]string{}}
	b := &fakeBroker{modules: []domain.ProviderModule{{Name: "claude", Manifest: claudeManifest}, {Name: "fake-provider", Manifest: fakeManifest}, {Name: "broken", Err: "it printed garbage"}}, checkOK: true, checkText: "fine"}
	at := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	s.PutSetting("egress_never_hosts", `[]`)
	return s, v, b, &integrations.Providers{UoW: s, Broker: b, Vault: v, GlobalMount: "agent_orchestrator", NeverHit: neverHit, Now: func() time.Time { return at }}
}

func mod(b *fakeBroker, name string) int {
	return slices.IndexFunc(b.modules, func(m domain.ProviderModule) bool { return m.Name == name })
}

// neverHit stands in for pkg/ready NeverHit (cmd/ao wires the real one; the service may not import pkg/ready): a host, or a leading-dot domain covering it.
func neverHit(host string, never []string) (string, bool) {
	for _, n := range never {
		if n == host || (strings.HasPrefix(n, ".") && (host == n[1:] || strings.HasSuffix(host, n))) {
			return n, true
		}
	}
	return "", false
}

// Add makes the row, the key's credential (provider_key, <mount>/providers/<name>, the option's field), the history row and the vault write, then runs the check.
func TestAddProviderKeyCredentialAndCheck(t *testing.T) {
	s, v, b, p := newProviders(t)
	got, err := p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-secret-token")
	if err != nil {
		t.Fatal(err)
	}
	pv := got.Provider
	if pv.Name != "claude-max" || pv.Module != "claude" || pv.Auth != domain.AuthAnthropicOAuth || pv.Wire != "anthropic" || pv.BaseURL != "https://api.anthropic.com" || !pv.Enabled {
		t.Fatalf("the provider %+v", pv)
	}
	if pv.Key == nil || pv.Key.Name != "providers/claude-max/oauth_token" || pv.Key.Class != domain.ClassProviderKey || pv.Key.Vault.FullPath() != "agent_orchestrator/providers/claude-max" {
		t.Fatalf("the key %+v", pv.Key)
	}
	if !slices.Equal(v.vals["providers/claude-max/oauth_token"], []string{"sk-an" + "t-oat01-secret-token"}) {
		t.Fatalf("the vault write: %v", v.vals)
	}
	if !got.Check.OK || got.Check.Text != "fine" || !slices.Equal(b.calls, []string{"claude-max check"}) {
		t.Fatalf("the check: %+v, calls %v", got.Check, b.calls)
	}
	l, err := p.List(ctx)
	if err != nil || len(l) != 1 || l[0].Title != "Claude (Anthropic)" || l[0].Key == nil || l[0].Key.Value.Version != 1 || !l[0].LastCheck.OK || l[0].LastCheck.At.IsZero() {
		t.Fatalf("List: %v %+v", err, l)
	}
	hist, _ := s.Read().History().Recent(ctx, 5)
	if len(hist) != 1 || hist[0].Action != "provider.added" || !strings.Contains(hist[0].Summary, "providers/claude-max/oauth_token") || strings.Contains(hist[0].Summary, "secret-token") {
		t.Fatalf("history: %+v", hist)
	}
	uses, _ := s.Read().Credentials().UsedBy(ctx, []domain.Credential{*pv.Key})
	if len(uses[pv.Key.ID]) != 1 || uses[pv.Key.ID][0].Kind != domain.UseProvider {
		t.Fatalf("the key's use: %+v", uses)
	}
	// the API key option of the same module, a name of the owner's, and a module with no key
	if got, err := p.Add(ctx, 1, "claude", domain.AuthAnthropicKey, "", "sk-an"+"t-api-x"); err != nil || got.Provider.Name != "claude-api" || got.Provider.Key.Vault.Field != "api_key" {
		t.Fatalf("the API key option: %v %+v", err, got.Provider)
	}
	calls := len(b.calls)
	if got, err := p.Add(ctx, 1, "fake-provider", "", "", ""); err != nil || got.Provider.Name != "fake-provider" || got.Provider.Key != nil || got.Provider.BaseURL != domain.TestBaseURL {
		t.Fatalf("a module with no key: %v %+v", err, got.Provider)
	}
	if len(b.calls) != calls {
		t.Fatalf("a sign-in option whose check is none was checked: %v", b.calls[calls:])
	}
}

// A failed check keeps the provider and its key, and says why; a rotation writes a new version and checks again.
func TestAFailedCheckKeepsTheProvider(t *testing.T) {
	_, v, b, p := newProviders(t)
	b.checkOK, b.checkText = false, "This is not a Claude subscription token."
	got, err := p.Add(ctx, 1, "claude", "", "mine", "not-a-token")
	if err != nil {
		t.Fatal(err)
	}
	if got.Check.OK || got.Check.Detail != "This is not a Claude subscription token." || got.Check.Text == got.Check.Detail || got.Check.Class == "" {
		t.Fatalf("the check keeps the module's words as its detail and the owner's sentence as its text: %+v", got.Check)
	}
	l, _ := p.List(ctx)
	if len(l) != 1 || l[0].Name != "mine" || l[0].LastCheck.OK || l[0].LastCheck.Detail != "This is not a Claude subscription token." || l[0].LastCheck.Text != got.Check.Text {
		t.Fatalf("the provider after a failed check: %+v", l)
	}
	b.checkOK, b.checkText = true, "ok now"
	c, err := p.SetKey(ctx, 1, "mine", "sk-an"+"t-oat01-good")
	if err != nil || !c.OK || len(v.vals["providers/mine/oauth_token"]) != 2 {
		t.Fatalf("the rotation: %v %+v %v", err, c, v.vals)
	}
	b.callErr = errors.New("the broker refused /provider/mine/check (HTTP 502): the connector's check failed")
	c, err = p.Check(ctx, 1, "mine")
	if err != nil || c.OK || c.Class != domain.ClassInternal || !strings.Contains(c.Detail, "HTTP 502") || strings.Contains(c.Text, "502") {
		t.Fatalf("a check whose module did not answer: %v %+v", err, c)
	}
}

// What Add refuses, each in words, with nothing written.
func TestAddRefusals(t *testing.T) {
	s, v, _, p := newProviders(t)
	for name, c := range map[string]struct {
		module string
		auth   domain.AuthKind
		pname  string
		key    string
		code   int
	}{
		"not installed":       {"nosuch", "", "", "k", 422},
		"did not answer":      {"broken", "", "", "k", 409},
		"a kind it lacks":     {"claude", domain.AuthBearer, "", "k", 422},
		"no key":              {"claude", "", "", " ", 422},
		"a key for auth none": {"fake-provider", "", "", "k", 422},
		"a bad name":          {"claude", "", "Claude Max", "k", 422},
		"not a module name":   {"../x", "", "", "k", 422},
	} {
		if _, err := p.Add(ctx, 1, c.module, c.auth, c.pname, c.key); integrations.Code(err) != c.code {
			t.Errorf("%s: want %d, got %v", name, c.code, err)
		}
	}
	if _, err := p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-b"); integrations.Code(err) != 422 {
		t.Errorf("a second claude-max: %v", err)
	}
	if l, _ := s.Read().Providers().List(ctx); len(l) != 1 || len(v.vals) != 1 {
		t.Fatalf("a refused add wrote something: %+v %v", l, v.vals)
	}
	none := &integrations.Providers{UoW: s}
	if _, err := none.Add(ctx, 1, "claude", "", "", "k"); integrations.Code(err) != 503 {
		t.Errorf("no broker: %v", err)
	}
}

// Models: the module's list and one model's limits, then the ticked ones added; a provider added by hand has no module to ask.
func TestModelsAndModelInfo(t *testing.T) {
	s, _, b, p := newProviders(t)
	if _, err := p.Add(ctx, 1, "claude", domain.AuthAnthropicKey, "", "sk-an"+"t-api-x"); err != nil {
		t.Fatal(err)
	}
	ms, err := p.ReadModels(ctx, "claude-api")
	if err != nil || len(ms.Models) != 2 || ms.Models[0].ID != "vendor/a" {
		t.Fatalf("ReadModels: %v %+v", err, ms)
	}
	mi, err := p.ModelInfo(ctx, "claude-api", "vendor/a")
	if err != nil || mi.ContextTokens != 200000 || mi.MaxOutputTokens != 8192 {
		t.Fatalf("ModelInfo: %v %+v", err, mi)
	}
	if err := p.AddModels(ctx, 1, "claude-api", ms.Models); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Read().Providers().Get(ctx, "claude-api")
	if len(got.Models) != 2 || got.Models[0].ContextTokens != 1000 || !got.Models[1].Vision || !got.Models[1].Enabled {
		t.Fatalf("models added: %+v", got.Models)
	}
	if !slices.Contains(b.calls, "claude-api models") || !slices.Contains(b.calls, "claude-api model_info") {
		t.Fatalf("calls %v", b.calls)
	}
	s.Do(ctx, func(ctx context.Context, r domain.Repos) error {
		_, err := r.Providers().Create(ctx, domain.Provider{Name: "placeholder", Wire: "openai", BaseURL: domain.TestBaseURL, Auth: domain.AuthNone, Enabled: true})
		return err
	})
	if _, err := p.ReadModels(ctx, "placeholder"); integrations.Code(err) != 409 {
		t.Errorf("a provider added by hand: %v", err)
	}
	if _, err := p.Check(ctx, 1, "placeholder"); integrations.Code(err) != 409 {
		t.Errorf("checking a provider added by hand: %v", err)
	}
}

// Remove refuses while an agent is on the provider and no model is picked, naming it (RemoveWith moves it: removal_test.go); when nothing uses it the row, the key's rows and the vault entry go, with one history row.
func TestRemoveProvider(t *testing.T) {
	s, v, _, p := newProviders(t)
	got, err := p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-x")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.AddModels(ctx, 1, "claude-max", []domain.ModelSpec{{ID: "claude-opus-5-5"}}); err != nil {
		t.Fatal(err)
	}
	s.PutAgentVersion(got.Provider.ID, "claude-opus-5-5", "deputy-owner")
	err = p.Remove(ctx, 1, "claude-max")
	var cr *domain.CannotRemove
	if !errors.As(err, &cr) || integrations.Code(err) != 409 || !strings.Contains(err.Error(), "agent deputy-owner needs another model") {
		t.Fatalf("a used provider, no replacement: %v", err)
	}
	if err := p.SetEnabled(ctx, 1, "claude-max", false); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Read().Providers().Get(ctx, "claude-max"); got.Enabled {
		t.Fatal("not disabled")
	}
	got2, err := p.Add(ctx, 1, "claude", domain.AuthAnthropicKey, "", "sk-an"+"t-api-x")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Remove(ctx, 1, "claude-api"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read().Providers().Get(ctx, "claude-api"); integrations.Code(err) != 404 {
		t.Fatalf("the removed provider: %v", err)
	}
	if _, err := s.Read().Credentials().Get(ctx, got2.Provider.Key.Name); integrations.Code(err) != 404 {
		t.Fatalf("the removed provider's key row: %v", err)
	}
	if !slices.Equal(v.destroyed, []string{"providers/claude-api/api_key"}) {
		t.Fatalf("destroyed %v", v.destroyed)
	}
	hist, _ := s.Read().History().Recent(ctx, 1)
	if len(hist) != 1 || hist[0].Action != "provider.removed" {
		t.Fatalf("history %+v", hist)
	}
	if _, err := p.Add(ctx, 1, "claude", domain.AuthAnthropicKey, "spare", "sk-an"+"t-api-y"); err != nil {
		t.Fatal(err)
	}
	v.fail = errors.New("the vault refused")
	if err := p.Remove(ctx, 1, "spare"); err == nil {
		t.Fatal("a remove whose vault delete failed succeeded")
	}
	if _, err := s.Read().Providers().Get(ctx, "spare"); err != nil {
		t.Fatalf("a remove whose vault delete failed took the provider: %v", err)
	}
}

// MUST 4 (design M3 §4.5): a module whose host is on the never list is refused at Add, in words that name the module, the host and where the list is, and nothing is
// written; the module list says the same before the form. Otherwise every run of the provider would be refused at Prepare by the wall (launcher.CheckHosts), too late.
func TestAddRefusesAProviderWhoseHostIsOnTheNeverList(t *testing.T) {
	s, v, b, p := newProviders(t)
	for _, never := range []string{`["api.anthropic.com"]`, `[".anthropic.com"]`} {
		s.PutSetting("egress_never_hosts", never)
		_, err := p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-x")
		if integrations.Code(err) != 422 || !strings.Contains(err.Error(), "The module claude needs api.anthropic.com") || !strings.Contains(err.Error(), "never list (Settings → Limits)") || !strings.Contains(err.Error(), "choose another provider") {
			t.Fatalf("never list %s: want the refusal in words, got %v", never, err)
		}
		if w := p.Refused(ctx, b.modules[mod(b, "claude")]); !strings.Contains(w, "api.anthropic.com") {
			t.Fatalf("the module line does not say why it cannot be added: %q", w)
		}
	}
	if l, _ := s.Read().Providers().List(ctx); len(l) != 0 || len(v.vals) != 0 || len(b.calls) != 0 {
		t.Fatalf("a refused add wrote or called something: %+v %v %v", l, v.vals, b.calls)
	}
	if hist, _ := s.Read().History().Recent(ctx, 5); len(hist) != 0 {
		t.Fatalf("a refused add wrote history: %+v", hist)
	}
	// the fake provider reaches nothing: the never list cannot refuse it
	if _, err := p.Add(ctx, 1, "fake-provider", "", "", ""); err != nil {
		t.Fatalf("a module with no hosts: %v", err)
	}
	// a never list that cannot be read, or a rule not wired, is no add (the wall would not open either)
	s.PutSetting("egress_never_hosts", `"not a list"`)
	if _, err := p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-x"); integrations.Code(err) != 409 || !strings.Contains(err.Error(), "never list") {
		t.Fatalf("an unreadable never list: %v", err)
	}
	s.PutSetting("egress_never_hosts", `[]`)
	p.NeverHit = nil
	if _, err := p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-x"); integrations.Code(err) != 503 {
		t.Fatalf("no never-list rule wired: %v", err)
	}
}

// Q1: Add records what a run of the provider may reach (the module's egress hosts and its base URL's host) and the module's starting models, on; a test module reaches
// nothing, recorded as an empty list (not NULL, which is a row from before 0728).
func TestAddRecordsTheHostsAndTheStartingModels(t *testing.T) {
	s, _, b, p := newProviders(t)
	b.modules[mod(b, "claude")].Manifest.Models = []domain.ModelSpec{{ID: "claude-opus-5-5", ContextTokens: 1000000, MaxOutputTokens: 128000, Vision: true}, {ID: "claude-haiku-5-5"}}
	if _, err := p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-x"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Read().Providers().Get(ctx, "claude-max")
	if !slices.Equal(got.EgressHosts, []string{"api.anthropic.com"}) {
		t.Fatalf("the hosts: %v", got.EgressHosts)
	}
	if len(got.Models) != 2 || got.Models[1].ID != "claude-opus-5-5" || got.Models[1].ContextTokens != 1000000 || !got.Models[1].Enabled || !got.Models[0].Enabled {
		t.Fatalf("the starting models: %+v", got.Models)
	}
	if hist, _ := s.Read().History().Recent(ctx, 1); !strings.Contains(hist[0].Summary, "may reach api.anthropic.com") || !strings.Contains(hist[0].Summary, "claude-opus-5-5") {
		t.Fatalf("the history row: %q", hist[0].Summary)
	}
	if _, err := p.Add(ctx, 1, "fake-provider", "", "", ""); err != nil {
		t.Fatal(err)
	}
	if f, _ := s.Read().Providers().Get(ctx, "fake-provider"); f.EgressHosts == nil || len(f.EgressHosts) != 0 || len(f.Hosts()) != 0 {
		t.Fatalf("a test module's hosts: %#v (hosts %v)", f.EgressHosts, f.Hosts())
	}
}

// A check takes the module's hosts again: a host it now names is recorded with a history row; one on the never list fails the check in words and keeps the old hosts.
func TestACheckTakesTheModulesHostsHeldToTheNeverList(t *testing.T) {
	s, _, b, p := newProviders(t)
	if _, err := p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-x"); err != nil {
		t.Fatal(err)
	}
	b.modules[mod(b, "claude")].Manifest.EgressHosts = []string{"api.anthropic.com", "mcp-proxy.anthropic.com"}
	s.PutSetting("egress_never_hosts", `["mcp-proxy.anthropic.com"]`)
	c, err := p.Check(ctx, 1, "claude-max")
	if err != nil || c.OK || c.Class != domain.ClassBlocked || !strings.Contains(c.Detail, "needs mcp-proxy.anthropic.com") {
		t.Fatalf("a check whose new host is never-listed: %v %+v", err, c)
	}
	if got, _ := s.Read().Providers().Get(ctx, "claude-max"); !slices.Equal(got.EgressHosts, []string{"api.anthropic.com"}) || got.LastCheck.OK {
		t.Fatalf("the hosts changed on a refused check: %+v", got)
	}
	s.PutSetting("egress_never_hosts", `[]`)
	if c, err := p.Check(ctx, 1, "claude-max"); err != nil || !c.OK {
		t.Fatalf("the check: %v %+v", err, c)
	}
	got, _ := s.Read().Providers().Get(ctx, "claude-max")
	if !slices.Equal(got.EgressHosts, []string{"api.anthropic.com", "mcp-proxy.anthropic.com"}) {
		t.Fatalf("the new hosts were not taken: %v", got.EgressHosts)
	}
	if hist, _ := s.Read().History().Recent(ctx, 1); hist[0].Action != "provider.egress" || !strings.Contains(hist[0].Summary, "mcp-proxy.anthropic.com") {
		t.Fatalf("history: %+v", hist)
	}
}

// List and Get pair a provider with the current harnesses whose manifest accepts its sign-in kind, proven first; none is said as none.
func TestProvidersPairWithTheHarnessesThatAcceptTheirSignIn(t *testing.T) {
	s, _, _, p := newProviders(t)
	s.PutHarness(domain.Harness{Name: "claude", Version: "2.1.311", Auth: []domain.AuthKind{domain.AuthAnthropicOAuth, domain.AuthAnthropicKey}, Proven: true})
	s.PutHarness(domain.Harness{Name: "pi", Version: "1.5.0", Auth: []domain.AuthKind{domain.AuthBearer, domain.AuthNone}, Proven: true})
	s.PutHarness(domain.Harness{Name: "fake", Version: "1", Auth: []domain.AuthKind{domain.AuthNone}})
	p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-x")
	p.Add(ctx, 1, "fake-provider", "", "", "")
	mx, err := p.Get(ctx, "claude-max")
	if err != nil || len(mx.Pairs) != 1 || mx.Pairs[0] != (domain.HarnessPair{Harness: "claude", Version: "2.1.311", Proven: true}) {
		t.Fatalf("claude-max pairs: %v %+v", err, mx.Pairs)
	}
	fk, _ := p.Get(ctx, "fake-provider")
	if len(fk.Pairs) != 2 || fk.Pairs[0].Harness != "pi" || fk.Pairs[1].Harness != "fake" || fk.Pairs[1].Proven {
		t.Fatalf("fake-provider pairs (proven first): %+v", fk.Pairs)
	}
	if _, err := p.Get(ctx, "nosuch"); integrations.Code(err) != 404 {
		t.Fatalf("a missing provider: %v", err)
	}
}

// The models page's changes (moved from Setup): add (twice refused; empty limits asked of the module), edit, refresh, switch off and on, remove (refused while an agent
// version holds it), each with a history row.
func TestChangeModel(t *testing.T) {
	s, _, b, p := newProviders(t)
	got, err := p.Add(ctx, 1, "claude", domain.AuthAnthropicKey, "", "sk-an"+"t-api-x")
	if err != nil {
		t.Fatal(err)
	}
	ch := func(c integrations.ModelChange) error { return p.ChangeModel(ctx, 1, "claude-api", c) }
	model := func(id string) domain.Model {
		pv, _ := s.Read().Providers().Get(ctx, "claude-api")
		for _, m := range pv.Models {
			if m.ID == id {
				return m
			}
		}
		return domain.Model{}
	}
	if err := ch(integrations.ModelChange{Action: "add", Model: "vendor/a"}); err != nil {
		t.Fatal(err)
	}
	if m := model("vendor/a"); m.ContextTokens != 200000 || m.MaxOutputTokens != 8192 || !m.Enabled || !slices.Contains(b.calls, "claude-api model_info") {
		t.Fatalf("an add with empty limits asks the module: %+v %v", m, b.calls)
	}
	if err := ch(integrations.ModelChange{Action: "add", Model: "vendor/a"}); integrations.Code(err) != 422 || !strings.Contains(err.Error(), "already") {
		t.Fatalf("a second add: %v", err)
	}
	if err := ch(integrations.ModelChange{Action: "add", Model: "has space"}); integrations.Code(err) != 422 {
		t.Fatalf("a model id with a space: %v", err)
	}
	if err := ch(integrations.ModelChange{Action: "edit", Model: "vendor/a", ContextTokens: 32000}); err != nil || model("vendor/a").ContextTokens != 32000 || model("vendor/a").MaxOutputTokens != 0 {
		t.Fatalf("edit: %v %+v", err, model("vendor/a"))
	}
	if err := ch(integrations.ModelChange{Action: "refresh", Model: "vendor/a"}); err != nil || model("vendor/a").ContextTokens != 200000 || model("vendor/a").MaxOutputTokens != 8192 {
		t.Fatalf("refresh: %v %+v", err, model("vendor/a"))
	}
	if err := ch(integrations.ModelChange{Action: "disable", Model: "vendor/a"}); err != nil || model("vendor/a").Enabled {
		t.Fatalf("disable: %v", err)
	}
	if err := ch(integrations.ModelChange{Action: "enable", Model: "vendor/a"}); err != nil || !model("vendor/a").Enabled {
		t.Fatalf("enable: %v", err)
	}
	s.PutAgentVersion(got.Provider.ID, "vendor/a", "engineer")
	if err := ch(integrations.ModelChange{Action: "remove", Model: "vendor/a"}); integrations.Code(err) != 409 || !strings.Contains(err.Error(), "needs another model") {
		t.Fatalf("removing a held model: %v", err)
	}
	if err := ch(integrations.ModelChange{Action: "edit", Model: "nosuch"}); integrations.Code(err) != 404 {
		t.Fatalf("a model the provider lacks: %v", err)
	}
	if err := ch(integrations.ModelChange{Action: "explode", Model: "vendor/a"}); integrations.Code(err) != 422 {
		t.Fatalf("an unknown action: %v", err)
	}
	ch(integrations.ModelChange{Action: "add", Model: "vendor/b", ContextTokens: 5})
	if err := ch(integrations.ModelChange{Action: "remove", Model: "vendor/b"}); err != nil || model("vendor/b").ID != "" {
		t.Fatalf("removing a free model: %v", err)
	}
	hist, _ := s.Read().History().Recent(ctx, 20)
	var acts []string
	for _, h := range hist {
		acts = append(acts, h.Action)
	}
	for _, want := range []string{"model.add", "model.edit", "model.refresh", "model.disable", "model.enable", "model.remove"} {
		if !slices.Contains(acts, want) {
			t.Errorf("no history row %s in %v", want, acts)
		}
	}
}

// Adding a model again does not switch on one the owner switched off.
func TestAddingAModelKeepsASwitchedOffOneOff(t *testing.T) {
	s, _, _, p := newProviders(t)
	if _, err := p.Add(ctx, 1, "claude", "", "", "sk-an"+"t-oat01-x"); err != nil {
		t.Fatal(err)
	}
	spec := []domain.ModelSpec{{ID: "claude-opus-9", ContextTokens: 1000}}
	if err := p.AddModels(ctx, 1, "claude-max", spec); err != nil {
		t.Fatal(err)
	}
	if err := p.ChangeModel(ctx, 1, "claude-max", integrations.ModelChange{Action: "disable", Model: "claude-opus-9"}); err != nil {
		t.Fatal(err)
	}
	spec[0].ContextTokens = 2000
	if err := p.AddModels(ctx, 1, "claude-max", spec); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Read().Providers().Get(ctx, "claude-max")
	i := slices.IndexFunc(got.Models, func(m domain.Model) bool { return m.ID == "claude-opus-9" })
	if i < 0 || got.Models[i].Enabled || got.Models[i].ContextTokens != 2000 {
		t.Fatalf("models: %+v", got.Models)
	}
}
