package integrations

import "testing"

var gitHubKind = HostConfig{URLKey: "api_url", RepoKey: "repo", TokenEnv: "GITHUB_TOKEN", WebURLKey: "web_url", Title: "GitHub",
	DefaultWebURL: "https://github.com", DefaultAPIURL: "https://api.github.com", APIPath: "/api/v3", BrowsePath: "/{repo}/blob/{branch}/{path}"}

// A host's API address follows from its address by its module's rule: the public instance's own API host, else the address with the module's path; Forgejo's is the address.
func TestTheAPIAddressFollowsTheModulesRule(t *testing.T) {
	forgejo := HostConfig{URLKey: "forgejo_url", RepoKey: "repo", TokenEnv: "FORGEJO_TOKEN"}
	for _, c := range []struct {
		h         HostConfig
		web, want string
	}{
		{gitHubKind, "https://github.com", "https://api.github.com"},
		{gitHubKind, "https://git.corp.example", "https://git.corp.example/api/v3"},
		{forgejo, "http://127.0.0.1:3030", "http://127.0.0.1:3030"},
		{forgejo, "https://codeberg.org", "https://codeberg.org"},
	} {
		if got := c.h.APIURLFor(c.web); got != c.want {
			t.Errorf("%s: %s, want %s", c.web, got, c.want)
		}
	}
	if gitHubKind.Kind("github") != "GitHub" || forgejo.Kind("forgejo") != "forgejo" {
		t.Error("a kind's name is its title, else the module's")
	}
}

// The manifest's description of a kind is held: the web url key among the config keys, a one-line title, a plain path, default addresses with no path, an API default only
// with the address it belongs to.
func TestHostConfigDescriptionIsHeld(t *testing.T) {
	keys := []string{"api_url", "web_url", "repo"}
	if err := gitHubKind.Validate(keys); err != nil {
		t.Fatal(err)
	}
	for name, spoil := range map[string]func(h *HostConfig){
		"web key":         func(h *HostConfig) { h.WebURLKey = "elsewhere" },
		"title":           func(h *HostConfig) { h.Title = "Git<b>Hub</b>" },
		"api path":        func(h *HostConfig) { h.APIPath = "api/v3?x" },
		"default path":    func(h *HostConfig) { h.DefaultWebURL = "https://github.com/login" },
		"api without web": func(h *HostConfig) { h.DefaultWebURL = "" },
		"plain http":      func(h *HostConfig) { h.DefaultAPIURL = "http://api.github.com" },
		"browse no repo":  func(h *HostConfig) { h.BrowsePath = "/x/blob/{branch}/{path}" },
		"browse no path":  func(h *HostConfig) { h.BrowsePath = "/{repo}/blob/{branch}" },
		"browse query":    func(h *HostConfig) { h.BrowsePath = "/{repo}/blob/{branch}?x={path}" },
	} {
		h := gitHubKind
		spoil(&h)
		if h.Validate(keys) == nil {
			t.Errorf("%s: accepted %+v", name, h)
		}
	}
}

// A project on a host with a web address key gets it in its effective config and in the config kept for a rollback, beside the API address and the repository.
func TestTheWebAddressIsFilledForAProject(t *testing.T) {
	h := CodeHost{Name: "github", Module: "github", WebURL: "https://github.com", APIURL: "https://api.github.com", HostConfig: gitHubKind, Token: &Credential{Name: "codehosts/github/token"}}
	cfg, sec := EffectiveConfig(h, "acme/app", map[string]any{"base": "trunk", "web_url": "https://old.example", "secrets": map[string]any{"X": "y"}})
	if cfg["api_url"] != "https://api.github.com" || cfg["web_url"] != "https://github.com" || cfg["repo"] != "acme/app" || cfg["base"] != "trunk" || len(sec) != 1 || sec["GITHUB_TOKEN"] != "codehosts/github/token" {
		t.Fatalf("effective: %v %v", cfg, sec)
	}
	kept := KeptForRollback(h, "acme/app", "", map[string]any{})
	if kept["web_url"] != "https://github.com" || kept["api_url"] != "https://api.github.com" || kept["repo"] != "acme/app" {
		t.Fatalf("kept: %v", kept)
	}
}

// A run's file links to the host's page of it by the module's browse_path; a kind that names none links to the repository's page.
func TestAFileLinksToItsPageByTheModulesRule(t *testing.T) {
	if got := gitHubKind.FileURL("https://github.com/", "acme/app", "card/APP-1", "docs/a.md"); got != "https://github.com/acme/app/blob/card/APP-1/docs/a.md" {
		t.Errorf("browse path: %s", got)
	}
	if got := (HostConfig{}).FileURL("http://127.0.0.1:3030", "acme/app", "main", "a.md"); got != "http://127.0.0.1:3030/acme/app" {
		t.Errorf("no browse path: %s", got)
	}
}
