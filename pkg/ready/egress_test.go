package ready

import (
	"slices"
	"testing"
)

// Q1 (design M3 §4.5): a run's egress list is the env's hosts for its mode, then its provider's hosts the env does not already list. An env that already lists the
// provider's host (production's, for every run of anthropic-max) gives exactly the list it gave before: the same hosts in the same order, nothing added.
func TestEgressHostsAddsTheProvidersHosts(t *testing.T) {
	env := []byte(`[{"host":"registry.npmjs.org","allowed_in":"both"},{"host":"api.anthropic.com","allowed_in":"both"},{"host":"rw-only.test","allowed_in":"rw"}]`)
	for _, c := range []struct {
		name     string
		env      []byte
		mode     string
		provider []string
		want     []string
	}{
		{"production: the env lists the provider's host", env, "rw", []string{"api.anthropic.com"}, []string{"registry.npmjs.org", "api.anthropic.com", "rw-only.test"}},
		{"listed in another case and with a final dot", []byte(`[{"host":"API.anthropic.com."}]`), "ro", []string{"api.anthropic.com"}, []string{"API.anthropic.com."}},
		{"a fresh install: the env lists nothing", []byte(`[]`), "ro", []string{"api.anthropic.com"}, []string{"api.anthropic.com"}},
		{"listed for the other mode only", env, "ro", []string{"openrouter.ai"}, []string{"registry.npmjs.org", "api.anthropic.com", "openrouter.ai"}},
		{"a module's two hosts", []byte(`[]`), "rw", []string{"a.example.com", "b.example.com"}, []string{"a.example.com", "b.example.com"}},
		{"a provider reaching nothing (the fake)", env, "ro", nil, []string{"registry.npmjs.org", "api.anthropic.com"}},
	} {
		got, err := EgressHosts(c.env, c.mode, c.provider)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v (%v), want %v", c.name, got, err, c.want)
		}
	}
	if _, err := EgressHosts([]byte(`{`), "ro", []string{"api.anthropic.com"}); err == nil {
		t.Error("an unreadable env list read as a list")
	}
}

// What a run of a provider reaches: its recorded hosts and its base URL's https host; a row from before 0728 (nil) its base URL's host alone; a plain http provider nothing.
func TestProviderHosts(t *testing.T) {
	for _, c := range []struct {
		recorded []string
		base     string
		want     []string
	}{
		{nil, "https://api.anthropic.com", []string{"api.anthropic.com"}}, // production's anthropic-max (module claude, no recorded hosts)
		{nil, "https://openrouter.ai/api/v1", []string{"openrouter.ai"}},
		{[]string{"api.anthropic.com"}, "https://api.anthropic.com", []string{"api.anthropic.com"}},
		{[]string{"models.example.com"}, "https://api.example.com/v1", []string{"models.example.com", "api.example.com"}},
		{[]string{}, "http://127.0.0.1:1/placeholder", []string{}},
		{nil, "http://127.0.0.1:1/placeholder", nil},
	} {
		if got := ProviderHosts(c.recorded, c.base); !slices.Equal(got, c.want) {
			t.Errorf("ProviderHosts(%v, %s) = %v, want %v", c.recorded, c.base, got, c.want)
		}
	}
}
