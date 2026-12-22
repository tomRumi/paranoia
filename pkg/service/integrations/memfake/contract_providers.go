package memfake

import (
	"context"
	"errors"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

func refusedWith(t *testing.T, what string, err error, code int) {
	t.Helper()
	var r contract.Refusal
	if !errors.As(err, &r) || r.Code != code {
		t.Errorf("%s: want a %d refusal, got %v", what, code, err)
	}
}

func createProvider(t *testing.T, b Backend, p integrations.Provider) integrations.Provider {
	t.Helper()
	var got integrations.Provider
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		var err error
		got, err = r.Providers().Create(ctx, p)
		return err
	}); err != nil {
		t.Fatalf("create %s: %v", p.Name, err)
	}
	return got
}

func getProvider(t *testing.T, b Backend, name string) integrations.Provider {
	t.Helper()
	p, err := b.UoW.Read().Providers().Get(bg, name)
	if err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	return p
}

// A provider is created, read back by name and in the list (by name), and a second one with the same name is refused; a missing one is a 404; a write through Read is refused.
func providersCreateGetList(t *testing.T, b Backend) {
	mx := createProvider(t, b, integrations.Provider{Name: "claude-max", Module: "claude", Wire: "anthropic", BaseURL: "https://api.anthropic.com", Auth: integrations.AuthAnthropicOAuth, Enabled: true, Note: "the Max token"})
	createProvider(t, b, integrations.Provider{Name: "by-hand", Wire: "openai", BaseURL: "https://example.test/v1", Auth: integrations.AuthNone})
	if mx.ID == 0 {
		t.Fatal("Create returned no id")
	}
	got := getProvider(t, b, "claude-max")
	if got.ID != mx.ID || got.Module != "claude" || got.Wire != "anthropic" || got.BaseURL != "https://api.anthropic.com" || got.Auth != integrations.AuthAnthropicOAuth ||
		!got.Enabled || got.Note != "the Max token" || got.Key != nil || len(got.Models) != 0 || !got.LastCheck.At.IsZero() || got.ModuleConfig == nil || len(got.ModuleConfig) != 0 {
		t.Fatalf("read back %+v", got)
	}
	if h := getProvider(t, b, "by-hand"); h.Module != "" || h.Enabled {
		t.Fatalf("a row with no module reads back %+v", h)
	}
	l, err := b.UoW.Read().Providers().List(bg)
	if err != nil || len(l) != 2 || l[0].Name != "by-hand" || l[1].Name != "claude-max" {
		t.Fatalf("List: %v %+v", err, l)
	}
	err = b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		_, err := r.Providers().Create(ctx, integrations.Provider{Name: "claude-max", Wire: "openai", BaseURL: "https://x.test", Auth: integrations.AuthNone})
		return err
	})
	refusedWith(t, "a second provider of the same name", err, 422)
	_, err = b.UoW.Read().Providers().Get(bg, "nosuch")
	refusedWith(t, "a missing provider", err, 404)
	if _, err := b.UoW.Read().Providers().Create(bg, integrations.Provider{Name: "outside", Wire: "openai", BaseURL: "https://x.test", Auth: integrations.AuthNone}); !errors.Is(err, integrations.ErrReadOnly) {
		t.Errorf("a create through Read: want ErrReadOnly, got %v", err)
	}
}

// The key credential is named by SetKey and read back with the provider; the credential's UsedBy names the provider, and its rows cannot go while it does. The check, the switch.
func providersKeyAndCheck(t *testing.T, b Backend) {
	p := createProvider(t, b, integrations.Provider{Name: "openrouter", Module: "openrouter", Wire: "openai", BaseURL: "https://openrouter.ai/api/v1", Auth: integrations.AuthBearer, Enabled: true})
	key := integrations.ProviderKey("agent_orchestrator", "openrouter", "api_key")
	at := time.Now().UTC().Truncate(time.Second)
	err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		rows, err := r.Credentials().Declare(ctx, b.Actor, []integrations.Credential{key})
		if err != nil {
			return err
		}
		key = rows[0]
		if err := r.Providers().SetKey(ctx, p.ID, key.ID); err != nil {
			return err
		}
		if err := r.Providers().RecordCheck(ctx, p.ID, integrations.Check{At: at, OK: false, Text: "OpenRouter refused the key (HTTP 401)."}); err != nil {
			return err
		}
		return r.Providers().SetEnabled(ctx, p.ID, false)
	})
	if err != nil {
		t.Fatal(err)
	}
	got := getProvider(t, b, "openrouter")
	if got.Key == nil || got.Key.ID != key.ID || got.Key.Name != "providers/openrouter/api_key" || got.Key.Class != integrations.ClassProviderKey || got.Key.Vault.FullPath() != "agent_orchestrator/providers/openrouter" || got.Key.Vault.Field != "api_key" || !got.Key.Scope.Global() {
		t.Fatalf("the key read back %+v", got.Key)
	}
	if !got.LastCheck.At.Equal(at) || got.LastCheck.OK || got.LastCheck.Text != "OpenRouter refused the key (HTTP 401)." || got.Enabled {
		t.Fatalf("the check or the switch read back %+v enabled %v", got.LastCheck, got.Enabled)
	}
	uses, err := b.UoW.Read().Credentials().UsedBy(bg, []integrations.Credential{key})
	if err != nil || len(uses[key.ID]) != 1 || uses[key.ID][0].Kind != integrations.UseProvider || uses[key.ID][0].Name != "openrouter" {
		t.Fatalf("the key's UsedBy: %v %+v", err, uses)
	}
	err = b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error { // a tombstone: the provider keeps naming the row
		_, err := r.Credentials().RemoveEntry(ctx, key.Vault.FullPath())
		return err
	})
	if err != nil {
		t.Fatalf("removing the rows of a key a provider names: %v", err)
	}
	err = b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		return r.Providers().SetEnabled(ctx, p.ID+1000, true)
	})
	refusedWith(t, "switching a provider that does not exist", err, 404)
}

// Models are added and changed in place; a model an agent version holds cannot be removed, nor its provider; an unused model and then the provider can.
func providersModelsAndRemove(t *testing.T, b Backend) {
	p := createProvider(t, b, integrations.Provider{Name: "claude-api", Module: "claude", Wire: "anthropic", BaseURL: "https://api.anthropic.com", Auth: integrations.AuthAnthropicKey, Enabled: true})
	put := func(m integrations.Model) error {
		return b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error { return r.Providers().PutModel(ctx, p.ID, m) })
	}
	if err := put(integrations.Model{ID: "claude-sonnet-5-5", Enabled: true, Vision: true}); err != nil {
		t.Fatal(err)
	}
	if err := put(integrations.Model{ID: "claude-haiku-4-5", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := put(integrations.Model{ID: "claude-sonnet-5-5", ContextTokens: 1000000, MaxOutputTokens: 64000, Vision: true, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	refusedWith(t, "a model of a provider that does not exist", b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		return r.Providers().PutModel(ctx, p.ID+1000, integrations.Model{ID: "x", Enabled: true})
	}), 404)
	b.PutAgentVersion(t, p.ID, "claude-sonnet-5-5", "engineer")
	got := getProvider(t, b, "claude-api")
	if len(got.Models) != 2 || got.Models[0].ID != "claude-haiku-4-5" || got.Models[1].ID != "claude-sonnet-5-5" {
		t.Fatalf("models %+v", got.Models)
	}
	if s := got.Models[1]; s.ContextTokens != 1000000 || s.MaxOutputTokens != 64000 || !s.Vision || s.Enabled || s.UsedBy != 1 {
		t.Fatalf("the changed model %+v", s)
	}
	if h := got.Models[0]; h.ContextTokens != 0 || h.MaxOutputTokens != 0 || h.Vision || !h.Enabled || h.UsedBy != 0 {
		t.Fatalf("the other model %+v", h)
	}
	uses, err := b.UoW.Read().Providers().UsedBy(bg, p.ID, "")
	if err != nil || len(uses) != 1 || uses[0].Kind != integrations.UseAgent || uses[0].Name != "engineer" {
		t.Fatalf("UsedBy %v %+v", err, uses)
	}
	rm := func(model string) error {
		return b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
			return r.Providers().RemoveModel(ctx, p.ID, model)
		})
	}
	if err := rm("claude-sonnet-5-5"); err != nil { // a tombstone: the agent version that holds it keeps naming it; the holders are the service's to release first
		t.Fatal(err)
	}
	refusedWith(t, "removing a model the provider does not have", rm("nosuch"), 404)
	refusedWith(t, "removing a model twice", rm("claude-sonnet-5-5"), 404)
	if err := rm("claude-haiku-4-5"); err != nil {
		t.Fatal(err)
	}
	if got := getProvider(t, b, "claude-api"); len(got.Models) != 0 {
		t.Fatalf("a removed model is still listed: %+v", got.Models)
	}
	if err := put(integrations.Model{ID: "claude-haiku-4-5", Enabled: true}); err != nil { // the same model again brings it back
		t.Fatal(err)
	}
	if got := getProvider(t, b, "claude-api"); len(got.Models) != 1 || got.Models[0].ID != "claude-haiku-4-5" {
		t.Fatalf("a model added again: %+v", got.Models)
	}
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error { return r.Providers().Remove(ctx, p.ID) }); err != nil { // an agent version names it: the row stays as a tombstone
		t.Fatal(err)
	}
	_, err = b.UoW.Read().Providers().Get(bg, "claude-api")
	refusedWith(t, "a removed provider", err, 404)
	if again := createProvider(t, b, integrations.Provider{Name: "claude-api", Module: "claude", Wire: "anthropic", BaseURL: "https://api.anthropic.com", Auth: integrations.AuthAnthropicKey, Enabled: true}); again.ID == p.ID {
		t.Fatal("a name used again got the removed row")
	}
	q := createProvider(t, b, integrations.Provider{Name: "spare", Wire: "openai", BaseURL: "https://x.test/v1", Auth: integrations.AuthNone, Enabled: true})
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		if err := r.Providers().PutModel(ctx, q.ID, integrations.Model{ID: "m", Enabled: true}); err != nil {
			return err
		}
		return r.Providers().Remove(ctx, q.ID)
	}); err != nil {
		t.Fatal(err)
	}
	_, err = b.UoW.Read().Providers().Get(bg, "spare")
	refusedWith(t, "a removed provider", err, 404)
}

// The hosts a run of a provider may reach are kept as given (nil stays nil: the base URL's host alone) and replaced by SetEgress; the current harnesses read back with the
// sign-in kinds of their manifests and whether each is proven.
func providersEgressAndHarnesses(t *testing.T, b Backend) {
	p := createProvider(t, b, integrations.Provider{Name: "claude-max", Module: "claude", Wire: "anthropic", BaseURL: "https://api.anthropic.com", Auth: integrations.AuthAnthropicOAuth, Enabled: true,
		EgressHosts: []string{"api.anthropic.com", "statsig.anthropic.com"}})
	createProvider(t, b, integrations.Provider{Name: "by-hand", Wire: "openai", BaseURL: "https://example.test/v1", Auth: integrations.AuthNone})
	if got := getProvider(t, b, "claude-max").EgressHosts; len(got) != 2 || got[0] != "api.anthropic.com" || got[1] != "statsig.anthropic.com" {
		t.Fatalf("the egress hosts read back %v", got)
	}
	if got := getProvider(t, b, "by-hand"); got.EgressHosts != nil || len(got.Hosts()) != 1 || got.Hosts()[0] != "example.test" {
		t.Fatalf("a row with no hosts reads back %v (hosts %v): want nil, and the base URL's host", got.EgressHosts, got.Hosts())
	}
	if err := b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		return r.Providers().SetEgress(ctx, p.ID, []string{"api.anthropic.com"})
	}); err != nil {
		t.Fatal(err)
	}
	if got := getProvider(t, b, "claude-max").EgressHosts; len(got) != 1 || got[0] != "api.anthropic.com" {
		t.Fatalf("SetEgress read back %v", got)
	}
	refusedWith(t, "SetEgress of a provider that does not exist", b.UoW.Do(bg, func(ctx context.Context, r integrations.Repos) error {
		return r.Providers().SetEgress(ctx, p.ID+1000, nil)
	}), 404)
	b.PutHarness(t, integrations.Harness{Name: "pi", Version: "1.5.0", Auth: []integrations.AuthKind{integrations.AuthBearer, integrations.AuthNone}, Proven: true})
	b.PutHarness(t, integrations.Harness{Name: "claude", Version: "2.1.311", Auth: []integrations.AuthKind{integrations.AuthAnthropicOAuth, integrations.AuthAnthropicKey}})
	hs, err := b.UoW.Read().Providers().Harnesses(bg)
	if err != nil || len(hs) != 2 || hs[0].Name != "claude" || hs[0].Version != "2.1.311" || hs[0].Proven || len(hs[0].Auth) != 2 || hs[1].Name != "pi" || !hs[1].Proven || hs[1].Auth[0] != integrations.AuthBearer {
		t.Fatalf("Harnesses: %v %+v", err, hs)
	}
}
