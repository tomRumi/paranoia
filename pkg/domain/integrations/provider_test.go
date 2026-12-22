package integrations

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func providerVerb(v string) bool {
	return slices.Contains([]string{"manifest", "check", "models", "model_info"}, v)
}

func goodManifest() ProviderManifest {
	return ProviderManifest{Profile: "provider", Title: "Claude (Anthropic)", Wire: "anthropic", DefaultBaseURL: "https://api.anthropic.com", Verbs: []string{"manifest", "check", "models", "model_info"},
		EgressHosts: []string{"api.anthropic.com"}, Models: []ModelSpec{{ID: "claude-opus-5-5"}},
		Auth: []AuthOption{
			{Kind: AuthAnthropicOAuth, Label: "Max token", VaultField: "oauth_token", Default: true, Proxy: "never", Check: "format", Pattern: "^sk-an" + "t-oat01-", HowTo: "claude setup-token"},
			{Kind: AuthAnthropicKey, Label: "API key", VaultField: "api_key", Proxy: "possible", Check: "call", HowTo: "console"},
		}}
}

// The manifest rule (design M3 §4.1): what a provider module may declare, and each refusal in words.
func TestProviderManifestValidate(t *testing.T) {
	if err := goodManifest().Validate(providerVerb); err != nil {
		t.Fatal(err)
	}
	fake := ProviderManifest{Profile: "provider", Title: "Fake", Wire: "openai", DefaultBaseURL: TestBaseURL, Verbs: []string{"manifest", "check"}, Test: true,
		Auth: []AuthOption{{Kind: AuthNone, Label: "No key", Default: true, Proxy: "never", Check: "none"}}}
	if err := fake.Validate(providerVerb); err != nil {
		t.Fatalf("the fake provider: %v", err)
	}
	for name, c := range map[string]struct {
		change func(*ProviderManifest)
		says   string
	}{
		"two defaults":                {func(m *ProviderManifest) { m.Auth[1].Default = true }, "exactly one default"},
		"no default":                  {func(m *ProviderManifest) { m.Auth[0].Default = false }, "exactly one default"},
		"an unknown auth kind":        {func(m *ProviderManifest) { m.Auth[1].Kind = "aws_sigv4" }, "not one the harnesses accept"},
		"a kind twice":                {func(m *ProviderManifest) { m.Auth[1].Kind = AuthAnthropicOAuth }, "offered twice"},
		"a private base URL":          {func(m *ProviderManifest) { m.DefaultBaseURL = "https://192.168.1.20:11434/v1" }, "private-ok.conf"},
		"a loopback base URL":         {func(m *ProviderManifest) { m.DefaultBaseURL = "https://localhost/v1" }, "private-ok.conf"},
		"a tailnet base URL":          {func(m *ProviderManifest) { m.DefaultBaseURL = "https://box.example-net.ts.net/v1" }, "private-ok.conf"},
		"plain http":                  {func(m *ProviderManifest) { m.DefaultBaseURL = "http://api.example.com/v1" }, "public https"},
		"the placeholder, not a test": {func(m *ProviderManifest) { m.DefaultBaseURL = TestBaseURL }, "public https"},
		"a private egress host":       {func(m *ProviderManifest) { m.EgressHosts = []string{"10.0.0.5"} }, "private-ok.conf"},
		"a .local egress host":        {func(m *ProviderManifest) { m.EgressHosts = []string{"ollama.local"} }, "private-ok.conf"},
		"an egress URL":               {func(m *ProviderManifest) { m.EgressHosts = []string{"https://api.anthropic.com"} }, "not a host name"},
		"a verb of another profile":   {func(m *ProviderManifest) { m.Verbs = append(m.Verbs, "merge") }, `"merge"`},
		"no check verb":               {func(m *ProviderManifest) { m.Verbs = []string{"manifest", "models"} }, "manifest and check"},
		"another wire":                {func(m *ProviderManifest) { m.Wire = "gemini" }, "wire"},
		"no title":                    {func(m *ProviderManifest) { m.Title = " " }, "title"},
		"a format check, no pattern":  {func(m *ProviderManifest) { m.Auth[0].Pattern = "" }, "needs a pattern"},
		"a pattern that is not one":   {func(m *ProviderManifest) { m.Auth[0].Pattern = "(" }, "does not compile"},
		"a key with no field":         {func(m *ProviderManifest) { m.Auth[1].VaultField = "" }, "vault_field"},
		"no how_to":                   {func(m *ProviderManifest) { m.Auth[1].HowTo = "" }, "how_to"},
		"an unknown proxy":            {func(m *ProviderManifest) { m.Auth[1].Proxy = "maybe" }, "proxy"},
		"a model with a space":        {func(m *ProviderManifest) { m.Models = []ModelSpec{{ID: "a b"}} }, "no spaces"},
		"the wrong profile":           {func(m *ProviderManifest) { m.Profile = "site" }, "profile"},
	} {
		m := goodManifest()
		m.Auth = slices.Clone(m.Auth)
		c.change(&m)
		err := m.Validate(providerVerb)
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: want a refusal saying %q, got %v", name, c.says, err)
		}
	}
	f := fake
	f.EgressHosts = []string{"example.com"}
	if err := f.Validate(providerVerb); err == nil {
		t.Error("a test module that names an egress host")
	}
	f = fake
	f.DefaultBaseURL = "http://127.0.0.1:8080/v1"
	if err := f.Validate(providerVerb); err == nil {
		t.Error("a test module on another loopback address")
	}
}

func TestPrivateHost(t *testing.T) {
	for h, want := range map[string]bool{"api.anthropic.com": false, "openrouter.ai": false, "8.8.8.8": false, "127.0.0.1": true, "10.1.2.3": true, "172.20.0.1": true, "172.32.0.1": false,
		"192.168.0.10": true, "100.100.1.1": true, "169.254.169.254": true, "::1": true, "[fd00::1]": true, "localhost": true, "ollama.local": true, "box.ts.net": true, "x.internal": true} {
		if got := PrivateHost(h); got != want {
			t.Errorf("PrivateHost(%s) = %v, want %v", h, got, want)
		}
	}
}

// EnvVarFor is the broker's old EnvNameFor, unchanged: the Claude CLI's two variables and Pi's.
func TestEnvVarFor(t *testing.T) {
	for k, want := range map[AuthKind]string{AuthAnthropicOAuth: "CLAUDE_CODE_OAUTH_TOKEN", AuthAnthropicKey: "ANTHROPIC_API_KEY", AuthBearer: "PROVIDER_API_KEY", AuthNone: "", "other": ""} {
		if got := EnvVarFor(k); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
}

func TestProviderNamesAndKey(t *testing.T) {
	m := goodManifest()
	if n := DefaultProviderName("claude", m, AuthAnthropicOAuth); n != "claude-max" {
		t.Errorf("Max: %s", n)
	}
	if n := DefaultProviderName("claude", m, AuthAnthropicKey); n != "claude-api" {
		t.Errorf("API key: %s", n)
	}
	m.Auth = m.Auth[:1]
	if n := DefaultProviderName("openrouter", m, AuthBearer); n != "openrouter" {
		t.Errorf("one option: %s", n)
	}
	for _, bad := range []string{"", "Claude", "a b", "a--b", "-a", strings.Repeat("a", 41)} {
		if ValidateProviderName(bad) == nil {
			t.Errorf("the name %q was accepted", bad)
		}
	}
	k := ProviderKey("agent_orchestrator", "claude-max", "oauth_token")
	if k.Name != "providers/claude-max/oauth_token" || k.Vault.FullPath() != "agent_orchestrator/providers/claude-max" || k.Class != ClassProviderKey || !ManagedVaultPath("agent_orchestrator/memory/x") || ManagedVaultPath(k.Vault.FullPath()) {
		t.Errorf("the key row %+v", k)
	}
	if h := goodManifest().Hosts(); !slices.Equal(h, []string{"api.anthropic.com"}) {
		t.Errorf("Hosts: %v", h)
	}
	if w := (AuthOption{Kind: AuthAnthropicOAuth, Proxy: "never"}).KeyWords(); !strings.Contains(w, "The agent can read it") || !strings.Contains(w, "cannot change") {
		t.Errorf("the Max token's words: %s", w)
	}
}

// Fable NIT 3 on #26: a module naming more hosts than providers.egress_hosts holds (0728: 20) is refused at validation, in words, not by Postgres at Add.
func TestAManifestNamesAtMostTwentyEgressHosts(t *testing.T) {
	m := goodManifest()
	for i := 0; i < MaxEgressHosts; i++ {
		m.EgressHosts = append(m.EgressHosts, fmt.Sprintf("h%d.example.com", i))
	}
	m.EgressHosts = m.EgressHosts[:MaxEgressHosts]
	if err := m.Validate(func(string) bool { return true }); err != nil {
		t.Fatalf("20 hosts: %v", err)
	}
	m.EgressHosts = append(m.EgressHosts, "one-more.example.com")
	if err := m.Validate(func(string) bool { return true }); err == nil || !strings.Contains(err.Error(), "at most 20") {
		t.Fatalf("21 hosts: %v", err)
	}
}

// 9C: the key stays with the broker only for a provider that has a key and a sign-in kind a harness reads from a variable; the placeholder is never empty and never a key.
func TestKeyViaBrokerAndItsPlaceholder(t *testing.T) {
	for _, tc := range []struct {
		a      AuthKind
		hasKey bool
		want   bool
	}{{AuthAnthropicOAuth, true, false}, {AuthAnthropicKey, true, true}, {AuthBearer, true, true}, {AuthBearer, false, false}, {AuthNone, true, false}} {
		if got := KeyViaBroker(tc.a, tc.hasKey); got != tc.want {
			t.Errorf("%s key=%v: %v", tc.a, tc.hasKey, got)
		}
	}
}
