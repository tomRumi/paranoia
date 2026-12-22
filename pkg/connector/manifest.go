package connector

// The manifest verb's answer (design 4.6): what a connector says it is, the profile it serves, its verbs and config keys, a code connector's repository and a code host
// module's host_config, a provider module's whole manifest; and the contract's checks of it.

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"agent_orchestrator/pkg/domain/integrations"
)

// Manifest is the answer to the manifest verb.
type Manifest struct {
	Verbs      []string `json:"verbs"`
	ConfigKeys []string `json:"config_keys"`
	// ConfigDefaults are the values the connector itself uses for config keys a project's connector_config does not name (what holds for the connector's kind of target, whichever
	// project selects it); naming a key in connector_config overrides its default. Every key must be one of ConfigKeys. The product shows them in the project's connector settings
	// (the connector-settings screen reads them from the manifest verb and never copies them into connector_config: the connector stays their one source).
	ConfigDefaults map[string]any `json:"config_defaults"`
	PublishIsNoop  bool           `json:"publish_is_noop"`
	Profile        string         `json:"profile,omitempty"` // site, code or provider (Profiles); empty is DefaultProfile
	Test           bool           `json:"test,omitempty"`    // a test module (seed/connectors, installed only with --test-modules); pages mark it
	// Git is where a code connector's repository is cloned from, read from the project's config (no network): the product's git keeps its working copy in step with it (pkg/gitsync).
	// nil: the config does not name a repository (the catalog's listing, which asks with no config).
	Git *Git `json:"git,omitempty"`
	// HostConfig says which config keys hold a code host's address and the repository, and the environment name of the bot token: a code module that names it (and offers
	// host_check) can be registered as a code host (design M3 §5.1).
	HostConfig *integrations.HostConfig `json:"host_config,omitempty"`
}

// Git is a code connector's repository as git reaches it.
type Git struct {
	URL      string `json:"url"`       // the clone address, http(s)://host/owner/name.git
	Base     string `json:"base"`      // the branch merges go to; the product's working copy calls it main
	TokenEnv string `json:"token_env"` // which of the connector's secrets (its environment name in connector_config "secrets") git presents to the host
	// User is the user name git presents with the token as its password (HTTP basic: GitHub takes x-access-token); "" = the token alone, as "Authorization: token" (Forgejo).
	User string `json:"user,omitempty"`
}

// ProfileName is the profile the manifest names, DefaultProfile when it names none.
func (m Manifest) ProfileName() string {
	if m.Profile == "" {
		return DefaultProfile
	}
	return m.Profile
}

// Offered is one installed connector and what it says about itself (its manifest answer: verbs, config_keys, config_defaults).
type Offered struct {
	Name     string   `json:"name"`
	Manifest Manifest `json:"manifest"`
	// Provider is a provider module's whole manifest (title, wire, sign-in options, hosts, models); nil for a site or code connector.
	Provider *integrations.ProviderManifest `json:"provider,omitempty"`
	Err      string                         `json:"err,omitempty"`
}

// ReadOffered is one connector's listing from its manifest answer (already checked by Validate): the manifest, and a provider module's whole manifest.
func ReadOffered(name string, raw []byte) Offered {
	o := Offered{Name: name}
	if err := json.Unmarshal(raw, &o.Manifest); err != nil {
		o.Err = err.Error()
		return o
	}
	if o.Manifest.ProfileName() == integrations.ProviderProfile {
		var pm integrations.ProviderManifest
		if err := json.Unmarshal(raw, &pm); err != nil {
			o.Err = err.Error()
			return o
		}
		o.Provider = &pm
	}
	return o
}

// ForProjects says whether a project may name the connector: a site or a code connector. A provider module serves no project.
func (o Offered) ForProjects() bool { return o.Manifest.ProfileName() != integrations.ProviderProfile }

// Offers says whether the manifest lists the verb.
func (m Manifest) Offers(verb string) bool {
	for _, v := range m.Verbs {
		if v == verb {
			return true
		}
	}
	return false
}

func validateManifest(out []byte, m map[string]json.RawMessage, bad func(string, ...any) error) error {
	var mf Manifest
	if json.Unmarshal(out, &mf) != nil || m["verbs"] == nil || len(mf.Verbs) == 0 {
		return bad(`"verbs" must list the verbs offered`)
	}
	p := mf.ProfileName()
	if Profiles[p] == nil {
		return bad("names the profile %q, which is not one of the contract (site, code, provider)", p)
	}
	if p == integrations.ProviderProfile {
		var pm integrations.ProviderManifest
		if err := json.Unmarshal(out, &pm); err != nil {
			return bad("the provider manifest does not read: %v", err)
		}
		if err := pm.Validate(func(v string) bool { return InProfile(p, v) }); err != nil {
			return bad("%s", err.Error())
		}
	}
	for _, v := range mf.Verbs {
		if !InProfile(p, v) {
			return bad("offers %q, which is not a verb of the %s profile", v, p)
		}
	}
	var noop bool
	if m["publish_is_noop"] != nil && json.Unmarshal(m["publish_is_noop"], &noop) != nil {
		return bad(`"publish_is_noop" must be true or false`)
	}
	for k := range mf.ConfigDefaults {
		if !slices.Contains(mf.ConfigKeys, k) {
			return bad("has a default for %q, which is not one of its config_keys", k)
		}
	}
	if h := mf.HostConfig; h != nil {
		if p != "code" {
			return bad(`"host_config" is a code host module's; this manifest is of the %s profile`, p)
		}
		if err := h.Validate(mf.ConfigKeys); err != nil {
			return bad("%s", err.Error())
		}
		if !mf.Offers("host_check") {
			return bad(`names "host_config" but does not offer host_check: a code host is checked before it is used`)
		}
	}
	if mf.Offers("host_check") && mf.HostConfig == nil {
		return bad(`offers host_check but names no "host_config": the product cannot fill a project's config from the host`)
	}
	if g := mf.Git; g != nil {
		if p != "code" {
			return bad(`"git" is a code connector's repository; this manifest is of the %s profile`, p)
		}
		if !strings.HasPrefix(g.URL, "https://") && !strings.HasPrefix(g.URL, "http://") || !refRe.MatchString(g.Base) || !envRe.MatchString(g.TokenEnv) {
			return bad(`"git" must name an http(s) clone address, the base branch and the environment name of the token`)
		}
		if g.User != "" && !gitUserRe.MatchString(g.User) {
			return bad(`"git" "user" must be a plain user name (letters, digits, ., _ and -)`)
		}
	}
	return nil
}

// refRe is a branch name git and the product's script take without question.
var refRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)

// gitUserRe is a user name git sends with the token (HTTP basic).
var gitUserRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
