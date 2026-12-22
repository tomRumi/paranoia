package connector

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/integrations"
)

// The verb namespace is global (Validate reads the verb alone, design M3 SHOULD 5): every verb is in Verbs once, has a row in requiredIn, and no verb of the provider profile
// but check (one answer shape) is another profile's too.
func TestTheVerbTableCoversEveryProfile(t *testing.T) {
	seen := map[string]bool{}
	for _, v := range Verbs {
		if seen[v] {
			t.Errorf("%s is twice in Verbs", v)
		}
		seen[v] = true
		if _, ok := requiredIn[v]; !ok {
			t.Errorf("%s has no row in requiredIn", v)
		}
	}
	for p, vs := range Profiles {
		for _, v := range vs {
			if !seen[v] {
				t.Errorf("%s of profile %s is not in Verbs", v, p)
			}
		}
	}
	for _, v := range Profiles["provider"] {
		for _, other := range []string{"site", "code"} {
			if v != "manifest" && v != "check" && InProfile(other, v) {
				t.Errorf("the provider verb %s is also the %s profile's: one name, two answers", v, other)
			}
		}
	}
	if !InProfile("provider", "models") || InProfile("site", "model_info") || !ValidVerb("model_info") {
		t.Error("the provider profile's verbs")
	}
	if _, err := request("claude", ProviderWork, "model_info", map[string]any{}); !errors.Is(err, ErrRequest) {
		t.Errorf("model_info without a model: %v", err)
	}
	if _, err := request("claude", ProviderWork, "models", nil); err != nil {
		t.Errorf("the provider work directory is a name the runner takes: %v", err)
	}
}

const goodProvider = `{"profile":"provider","verbs":["manifest","check","models","model_info"],"title":"X","wire":"openai","default_base_url":"https://api.x.example/v1",
	"auth":[{"kind":"bearer","label":"key","vault_field":"api_key","default":true,"proxy":"possible","check":"call","how_to":"make one"}],"egress_hosts":["api.x.example"]}`

func provider(change func(m map[string]any)) string {
	var m map[string]any
	json.Unmarshal([]byte(goodProvider), &m)
	change(m)
	b, _ := json.Marshal(m)
	return string(b)
}

// The provider profile's manifest refusals (design M3 PR 3a) and its three answers.
func TestTheProviderProfileAndItsAnswers(t *testing.T) {
	auth := func(m map[string]any) map[string]any { return m["auth"].([]any)[0].(map[string]any) }
	for _, c := range []struct {
		name, verb, out string
		ok              bool
	}{
		{"a good manifest", "manifest", goodProvider, true},
		{"two defaults", "manifest", provider(func(m map[string]any) {
			m["auth"] = append(m["auth"].([]any), map[string]any{"kind": "none", "label": "none", "default": true, "proxy": "never", "check": "none"})
		}), false},
		{"an unknown auth kind", "manifest", provider(func(m map[string]any) { auth(m)["kind"] = "aws_sigv4" }), false},
		{"a private base URL", "manifest", provider(func(m map[string]any) { m["default_base_url"] = "https://10.0.0.7:11434/v1" }), false},
		{"a loopback base URL", "manifest", provider(func(m map[string]any) { m["default_base_url"] = "http://127.0.0.1:11434/v1" }), false},
		{"a verb of another profile", "manifest", provider(func(m map[string]any) { m["verbs"] = []string{"manifest", "check", "publish"} }), false},
		{"a provider verb in the site profile", "manifest", `{"verbs":["manifest","models"]}`, false},
		{"check: ok and text", "check", `{"ok":false,"text":"refused (401)","account":"me"}`, true},
		{"check: text not a text", "check", `{"ok":true,"text":3}`, false},
		{"models", "models", `{"models":[{"id":"a","context_tokens":1000,"max_output_tokens":10,"vision":true},{"id":"b"}],"text":"from the list"}`, true},
		{"models: no list", "models", `{"models":{"id":"a"}}`, false},
		{"models: no id", "models", `{"models":[{"context_tokens":1}]}`, false},
		{"models: a negative limit", "models", `{"models":[{"id":"a","context_tokens":-1}]}`, false},
		{"model_info", "model_info", `{"context_tokens":200000,"max_output_tokens":8192}`, true},
		{"model_info: not known, with words", "model_info", `{"context_tokens":0,"max_output_tokens":0,"problem":"type them"}`, true},
		{"model_info: a missing limit", "model_info", `{"context_tokens":200000}`, false},
		{"model_info: a text for a number", "model_info", `{"context_tokens":"200000","max_output_tokens":1}`, false},
	} {
		err := Validate(c.verb, []byte(c.out))
		if (err == nil) != c.ok {
			t.Errorf("%s: got %v, want ok=%v", c.name, err, c.ok)
		}
		if err != nil && !errors.Is(err, ErrAnswer) {
			t.Errorf("%s: %v is not ErrAnswer", c.name, err)
		}
	}
	o := ReadOffered("x", []byte(goodProvider))
	if o.Err != "" || o.Provider == nil || o.Provider.Title != "X" || o.ForProjects() {
		t.Fatalf("a provider module's listing: %+v", o)
	}
	if s := ReadOffered("fake", []byte(`{"verbs":["manifest","check"]}`)); s.Provider != nil || !s.ForProjects() {
		t.Fatalf("a site connector's listing: %+v", s)
	}
}

// stubProviders answers the few endpoints the claude and openrouter modules call, with the answers recorded from the real APIs (testdata: OpenRouter's public model list and
// both refusals as they came; the accepted answers in the documented shape). The key must come as the module sends it; anything else is the API's refusal.
func stubProviders(t *testing.T, key string) *httptest.Server {
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		send := func(code int, file string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			w.Write(read(file))
		}
		switch {
		case r.URL.Path == "/api/v1/models":
			send(200, "openrouter/models.json")
		case r.URL.Path == "/api/v1/key" && r.Header.Get("Authorization") == "Bearer "+key:
			send(200, "openrouter/key.json")
		case r.URL.Path == "/api/v1/key":
			send(401, "openrouter/key-401.json")
		case strings.HasPrefix(r.URL.Path, "/v1/") && (r.Header.Get("x-api-key") != key || r.Header.Get("anthropic-version") == ""):
			send(401, "anthropic/models-401.json")
		case r.URL.Path == "/v1/models":
			send(200, "anthropic/models.json")
		case r.URL.Path == "/v1/models/claude-opus-5-5":
			send(200, "anthropic/model.json")
		case strings.HasPrefix(r.URL.Path, "/v1/models/"):
			send(404, "anthropic/model-404.json")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func providerRun(t *testing.T, r *Runner, name, verb string, in map[string]any, key string) (map[string]any, error) {
	t.Helper()
	var sec map[string]string
	if key != "" {
		sec = map[string]string{"PROVIDER_SECRET": key}
	}
	out, err := r.Run(context.Background(), name, ProviderWork, verb, in, map[string]any{"timeout_seconds": 30}, sec)
	if err != nil {
		return nil, err
	}
	if key != "" && strings.Contains(string(out), key) {
		t.Fatalf("%s %s printed the key", name, verb)
	}
	var m map[string]any
	json.Unmarshal(out, &m)
	return m, nil
}

// Each built-in module's manifest is a provider manifest the contract takes, with the sign-in options of design M3 §4.2.
func TestTheProviderModulesManifests(t *testing.T) {
	for name, exe := range map[string]string{"claude": "../../connectors/claude/connector", "openrouter": "../../connectors/openrouter/connector", "fake-provider": "../../seed/connectors/fake-provider/connector"} {
		r := installExe(t, exe, name)
		raw, err := r.Run(context.Background(), name, CatalogWork, "manifest", nil, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		o := ReadOffered(name, raw)
		if o.Provider == nil {
			t.Fatalf("%s: no provider manifest: %+v", name, o)
		}
		pm := *o.Provider
		d := pm.DefaultAuth()
		switch name {
		case "claude":
			if d.Kind != integrations.AuthAnthropicOAuth || d.Check != "format" || d.Proxy != "never" || !d.AgentCanRead || d.VaultField != "oauth_token" || !strings.Contains(d.HowTo, "claude setup-token") || pm.Wire != "anthropic" ||
				!slices.Equal(pm.EgressHosts, []string{"api.anthropic.com"}) || len(pm.Models) != 4 || pm.Test {
				t.Errorf("claude: %+v", pm)
			}
			var ids []string
			for _, m := range pm.Models {
				ids = append(ids, m.ID)
				if m.ContextTokens != 1000000 || m.MaxOutputTokens != 128000 || !m.Vision {
					t.Errorf("claude known model %+v: want 1000000 / 128000, vision", m)
				}
			}
			if !slices.Equal(ids, []string{"claude-fable-5-1", "claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"}) {
				t.Errorf("claude known models %v", ids)
			}
			if k, ok := pm.AuthOption(integrations.AuthAnthropicKey); !ok || k.Proxy != "possible" || k.Check != "call" || k.VaultField != "api_key" {
				t.Errorf("claude's API key option: %+v", k)
			}
		case "openrouter":
			if d.Kind != integrations.AuthBearer || pm.Wire != "openai" || pm.DefaultBaseURL != "https://openrouter.ai/api/v1" || !slices.Equal(pm.EgressHosts, []string{"openrouter.ai"}) || len(pm.Auth) != 1 {
				t.Errorf("openrouter: %+v", pm)
			}
		case "fake-provider":
			if d.Kind != integrations.AuthNone || !pm.Test || pm.DefaultBaseURL != integrations.TestBaseURL || len(pm.EgressHosts) != 0 {
				t.Errorf("fake-provider: %+v", pm)
			}
		}
	}
}

// The claude module: the Max token is checked by its form only and never sent; the API key is checked, listed and asked for limits on the (stubbed) Anthropic API.
func TestTheClaudeModule(t *testing.T) {
	const key = "sk-an" + "t-api03-TESTKEY-0123456789abcdef"
	srv := stubProviders(t, key)
	r := installExe(t, "../../connectors/claude/connector", "claude")
	oauth := map[string]any{"auth": "anthropic_oauth", "base_url": "http://127.0.0.1:1"} // an address that answers nothing: the token is never sent
	if m, err := providerRun(t, r, "claude", "check", oauth, "sk-an"+"t-oat01-TOKEN-0123456789abcdef"); err != nil || m["ok"] != true || !strings.Contains(m["text"].(string), "form") {
		t.Errorf("a Max token's check: %v %v", err, m)
	}
	if m, err := providerRun(t, r, "claude", "check", oauth, "sk-an"+"t-api03-NOT-A-TOKEN-0123456789"); err != nil || m["ok"] != false || !strings.Contains(m["text"].(string), "sk-an"+"t-oat01-") {
		t.Errorf("a pasted API key as the Max token: %v %v", err, m)
	}
	if m, err := providerRun(t, r, "claude", "models", oauth, "sk-an"+"t-oat01-TOKEN-0123456789abcdef"); err != nil || len(m["models"].([]any)) != 4 || !strings.HasPrefix(m["text"].(string), "Known models") {
		t.Errorf("the models with a Max token are the known models: %v %v", err, m)
	}
	if m, err := providerRun(t, r, "claude", "model_info", map[string]any{"auth": "anthropic_oauth", "base_url": "http://127.0.0.1:1", "model": "claude-opus-5-5"}, "sk-an"+"t-oat01-TOKEN-0123456789abcdef"); err != nil || m["context_tokens"] != float64(1000000) || m["max_output_tokens"] != float64(128000) || m["problem"] != nil {
		t.Errorf("limits with a Max token come from the known models: %v %v", err, m)
	}
	if m, err := providerRun(t, r, "claude", "model_info", map[string]any{"auth": "anthropic_oauth", "base_url": "http://127.0.0.1:1", "model": "claude-other"}, "sk-an"+"t-oat01-TOKEN-0123456789abcdef"); err != nil || m["problem"] == nil {
		t.Errorf("a model not among the known ones: %v %v", err, m)
	}
	api := map[string]any{"auth": "anthropic_key", "base_url": srv.URL}
	if m, err := providerRun(t, r, "claude", "check", api, key); err != nil || m["ok"] != true {
		t.Errorf("a good key: %v %v", err, m)
	}
	if m, err := providerRun(t, r, "claude", "check", api, "sk-an"+"t-api03-WRONG-0123456789abcdef"); err != nil || m["ok"] != false || !strings.Contains(m["text"].(string), "401") || !strings.Contains(m["text"].(string), "invalid x-api-key") {
		t.Errorf("a wrong key: %v %v", err, m)
	}
	m, err := providerRun(t, r, "claude", "models", api, key)
	if err != nil {
		t.Fatal(err)
	}
	if ms := m["models"].([]any); len(ms) != 2 || ms[0].(map[string]any)["context_tokens"] != float64(1000000) || ms[0].(map[string]any)["max_output_tokens"] != float64(128000) {
		t.Errorf("models with a key: %v", m)
	}
	in := map[string]any{"auth": "anthropic_key", "base_url": srv.URL, "model": "claude-opus-5-5"}
	if m, err := providerRun(t, r, "claude", "model_info", in, key); err != nil || m["context_tokens"] != float64(1000000) || m["max_output_tokens"] != float64(128000) {
		t.Errorf("model_info: %v %v", err, m)
	}
	in["model"] = "claude-nosuch"
	if m, err := providerRun(t, r, "claude", "model_info", in, key); err != nil || !strings.Contains(m["problem"].(string), "does not know") {
		t.Errorf("an unknown model: %v %v", err, m)
	}
	if _, err := providerRun(t, r, "claude", "check", map[string]any{"auth": "bearer", "base_url": srv.URL}, key); err == nil {
		t.Error("a sign-in kind the module does not have")
	}
	if _, err := providerRun(t, r, "claude", "check", map[string]any{"auth": "anthropic_key", "base_url": "http://api.example.com"}, key); err == nil {
		t.Error("a plain-http address that is not this machine")
	}
}

// The openrouter module: the key's check reads its label and credit; the models come from the public list (recorded), with vision from the input modalities.
func TestTheOpenRouterModule(t *testing.T) {
	const key = "sk-or" + "-v1-TESTKEY-0123456789abcdef"
	srv := stubProviders(t, key)
	r := installExe(t, "../../connectors/openrouter/connector", "openrouter")
	in := map[string]any{"auth": "bearer", "base_url": srv.URL + "/api/v1"}
	if m, err := providerRun(t, r, "openrouter", "check", in, key); err != nil || m["ok"] != true || !strings.Contains(m["text"].(string), "credit left $4.10") || m["account"] != "key-0e6...b3f" {
		t.Errorf("a good key: %v %v", err, m)
	}
	if m, err := providerRun(t, r, "openrouter", "check", in, "sk-or"+"-v1-WRONG-0123456789abcdef"); err != nil || m["ok"] != false || !strings.Contains(m["text"].(string), "401") {
		t.Errorf("a wrong key: %v %v", err, m)
	}
	if m, err := providerRun(t, r, "openrouter", "check", in, ""); err != nil || m["ok"] != false {
		t.Errorf("no key: %v %v", err, m)
	}
	m, err := providerRun(t, r, "openrouter", "models", in, key)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, x := range m["models"].([]any) {
		e := x.(map[string]any)
		byID[e["id"].(string)] = e
	}
	if d := byID["deepseek/deepseek-v4.1-flash-1017"]; d == nil || d["context_tokens"] != float64(1048576) || d["max_output_tokens"] != float64(943718) || d["vision"] != true {
		t.Errorf("deepseek: %v", d)
	}
	if n := byID["nvidia/switchyard"]; n == nil || n["vision"] != false || n["max_output_tokens"] != nil {
		t.Errorf("a text-only model with no answer limit: %v", n)
	}
	in["model"] = "anthropic/claude-fable-5.2"
	if m, err := providerRun(t, r, "openrouter", "model_info", in, key); err != nil || m["context_tokens"] != float64(1000000) || m["max_output_tokens"] != float64(128000) {
		t.Errorf("model_info: %v %v", err, m)
	}
	in["model"] = "vendor/nosuch"
	if m, err := providerRun(t, r, "openrouter", "model_info", in, key); err != nil || m["problem"] == nil {
		t.Errorf("an unknown model: %v %v", err, m)
	}
}

// The fake provider reaches nothing and needs no key; config.problem makes its check fail, for the tests of a failed check.
func TestTheFakeProviderModule(t *testing.T) {
	r := installExe(t, "../../seed/connectors/fake-provider/connector", "fake-provider")
	if m, err := providerRun(t, r, "fake-provider", "check", map[string]any{"auth": "none"}, ""); err != nil || m["ok"] != true {
		t.Errorf("check: %v %v", err, m)
	}
	out, err := r.Run(context.Background(), "fake-provider", ProviderWork, "check", nil, map[string]any{"problem": "told to refuse"}, nil)
	if err != nil || !strings.Contains(string(out), `"ok": false`) {
		t.Errorf("a failed check: %v %s", err, out)
	}
	if m, err := providerRun(t, r, "fake-provider", "model_info", map[string]any{"model": "fake-model"}, ""); err != nil || m["context_tokens"] != float64(200000) {
		t.Errorf("model_info: %v %v", err, m)
	}
}

// The Max subscription token is never put on an outbound request (lead's decision on Fable's MUST, #23): every verb of the claude module, for a provider whose sign-in is the
// token, is run against a stub that is the provider's base URL; the stub must see no request at all, so no Authorization or x-api-key header can carry the token.
func TestTheMaxTokenIsNeverSent(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path+" auth="+r.Header.Get("Authorization")+" key="+r.Header.Get("x-api-key"))
		w.WriteHeader(500)
	}))
	t.Cleanup(srv.Close)
	r := installExe(t, "../../connectors/claude/connector", "claude")
	const token = "sk-an" + "t-oat01-NEVER-SENT-0123456789abcdef"
	for _, v := range []string{"check", "models", "model_info"} {
		in := map[string]any{"auth": "anthropic_oauth", "base_url": srv.URL, "model": "claude-opus-5-5"}
		if _, err := providerRun(t, r, "claude", v, in, token); err != nil {
			t.Errorf("%s: %v", v, err)
		}
	}
	if len(seen) != 0 {
		t.Fatalf("the module sent requests for a subscription-token provider: %v", seen)
	}
}

// A call in ProviderWork is a provider module's: a verb of another profile is refused before anything runs (so ProviderWork means "provider module", not "no health guard").
func TestProviderWorkTakesOnlyProviderVerbs(t *testing.T) {
	r := installExe(t, "../../seed/connectors/fake/connector", "fake")
	for _, v := range []string{"publish", "restore", "health", "merge"} {
		if _, err := r.Run(context.Background(), "fake", ProviderWork, v, map[string]any{"key": "k", "card": "c", "ref": "u", "id": "i"}, nil, nil); !errors.Is(err, ErrRequest) {
			t.Errorf("%s in ProviderWork: want ErrRequest, got %v", v, err)
		}
	}
	if _, err := os.Stat(filepath.Join(r.WorkRoot, ProviderWork)); err == nil {
		t.Error("a refused call started the connector")
	}
}
