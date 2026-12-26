package integrations

import (
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
)

// Provider is a model provider an agent can run on.
type Provider struct {
	ID        int64
	Name      string // providers.name, e.g. claude-max
	Module    string // the installed provider module; "" = a row from before modules ("Added by hand")
	Title     string // from the module's manifest
	Wire      string // anthropic | openai
	BaseURL   string
	Auth      AuthKind
	Key       *Credential // class provider_key; nil for AuthNone (and for a row whose key was never named)
	Enabled   bool
	Note      string
	LastCheck Check
	// Refused is the run the provider refused (HTTP 401: the key does not work) when that was its newest ended run; zero otherwise. The check only reads the form of a token: a refused run is
	// what proved it dead (real run 2).
	Refused      Refusal
	Models       []Model
	Pairs        []HarnessPair
	ModuleConfig map[string]any // non-secret module settings (providers.module_config); empty today
	// EgressHosts is what a run of the provider may reach besides its environment's hosts (providers.egress_hosts, migration 0728): the module's egress_hosts and its base
	// URL's host as the manifest named them at Add or the last Check. nil = a row from before it: the base URL's https host (pkg/ready ProviderHosts is the run's rule).
	EgressHosts []string
}

// Refusal is a run a provider refused: the run and when it ended.
type Refusal struct {
	Run int64
	At  time.Time
}

// Hosts is what a run of the provider may reach for the model (design M3 §4.5, Q1): its recorded hosts, and its base URL's host when that is https. The run's own rule is
// pkg/ready ProviderHosts, the same union; this is the page's and the service's copy of it (the domain imports no pkg/ready).
func (p Provider) Hosts() []string {
	return hostsWith(p.EgressHosts, p.BaseURL)
}

func hostsWith(hosts []string, baseURL string) []string {
	out := slices.Clone(hosts)
	if u, err := url.Parse(baseURL); err == nil && u.Scheme == "https" && u.Hostname() != "" && !slices.ContainsFunc(out, func(h string) bool { return strings.EqualFold(h, u.Hostname()) }) {
		out = append(out, u.Hostname())
	}
	return out
}

// Harness is a current harness version as the provider page pairs it: its name, version, the sign-in kinds its manifest accepts, and whether its contract was proven.
type Harness struct {
	Name, Version string
	Auth          []AuthKind
	Proven        bool
}

// Accepts is whether a harness whose manifest lists the sign-in kinds auth works with a provider of kind k: none listed accepts any (as pkg/ready's pair has it). The save of a
// Config, the Config form's harness picker and the provider page all ask here.
func Accepts[K ~string](auth []K, k K) bool { return len(auth) == 0 || slices.Contains(auth, k) }

// PairsWith is the harnesses that accept the sign-in kind, proven first.
func PairsWith(hs []Harness, k AuthKind) []HarnessPair {
	var out []HarnessPair
	for _, h := range hs {
		if Accepts(h.Auth, k) {
			out = append(out, HarnessPair{Harness: h.Name, Version: h.Version, Proven: h.Proven})
		}
	}
	slices.SortStableFunc(out, func(a, b HarnessPair) int {
		switch {
		case a.Proven == b.Proven:
			return strings.Compare(a.Harness, b.Harness)
		case a.Proven:
			return -1
		}
		return 1
	})
	return out
}

// Model is one model of a provider.
type Model struct {
	ID                             string
	ContextTokens, MaxOutputTokens int // 0: not known
	Vision, Enabled                bool
	UsedBy                         int // agent versions on it
}

// HarnessPair is a current harness whose manifest accepts the provider's sign-in kind.
type HarnessPair struct {
	Harness, Version string
	Proven           bool
}

// ProviderProfile is the connector profile of a provider module (pkg/connector Profiles).
const ProviderProfile = "provider"

// ProviderManifest is the manifest answer of a module with profile "provider" (design M3 §4.1). pkg/connector holds an answer to it (Validate) before anything reads it.
type ProviderManifest struct {
	Profile        string       `json:"profile"`
	Title          string       `json:"title"`
	Wire           string       `json:"wire"`             // anthropic | openai: providers.wire; the harness speaks it
	DefaultBaseURL string       `json:"default_base_url"` // as the run reaches it: a public https address (Test: the placeholder)
	Auth           []AuthOption `json:"auth"`             // at least one; exactly one Default
	EgressHosts    []string     `json:"egress_hosts"`     // what a run of this provider must reach (design M3 §4.5)
	Models         []ModelSpec  `json:"models"`           // the starting list; the models verb may replace it
	Harnesses      []string     `json:"harnesses"`        // advice the page shows; the binding rule stays the auth kind (pkg/ready host.go)
	Verbs          []string     `json:"verbs"`
	Docs           string       `json:"docs,omitempty"` // one plain paragraph the page shows
	Test           bool         `json:"test,omitempty"` // a test module (installed only with --test-modules); the page marks it
}

// AuthOption is one way to sign in that a provider module offers.
type AuthOption struct {
	Kind         AuthKind `json:"kind"`
	Label        string   `json:"label"`
	VaultField   string   `json:"vault_field"` // the field of the provider's vault entry: oauth_token | api_key (ops/openbao/PATHS.md); "" for none
	Default      bool     `json:"default"`
	AgentCanRead bool     `json:"agent_can_read"` // true while the value reaches the run's container (all today)
	Proxy        string   `json:"proxy"`          // never | possible (a later broker proxy could hold it) | on
	Check        string   `json:"check"`          // call | format | none
	Pattern      string   `json:"pattern,omitempty"`
	HowTo        string   `json:"how_to"`
	SignIn       *SignIn  `json:"sign_in,omitempty"` // Paranoia can get this token itself (pkg/service/integrations SignIns)
}

// SignIn is what Paranoia needs to sign in to a subscription inside its own walled container and prove the token: the only hosts the sign-in reaches, and the model asked.
type SignIn struct {
	Hosts []string `json:"hosts"`
	Model string   `json:"model"`
}

// ModelSpec is a model as a module's manifest or models verb names it.
type ModelSpec struct {
	ID              string `json:"id"`
	ContextTokens   int    `json:"context_tokens,omitempty"`
	MaxOutputTokens int    `json:"max_output_tokens,omitempty"`
	Vision          bool   `json:"vision,omitempty"`
}

// ProviderModule is one installed provider module as the broker lists it (GET /connectors): its installed name and its manifest, or why it could not be read.
type ProviderModule struct {
	Name     string
	Manifest ProviderManifest
	Err      string
}

// The answers of the provider verbs (design M3 §4.1), as pkg/connector Validate holds them.
type (
	// CheckAnswer is the check verb's answer: whether the key works, and the words ("key accepted; credit left $4.10", or why not).
	CheckAnswer struct {
		OK      bool   `json:"ok"`
		Account string `json:"account,omitempty"`
		Text    string `json:"text,omitempty"`
		// Class names what went wrong when OK is false, from the closed vocabulary of ownerwords.go (auth, no_credential, forbidden, unreachable, not_found, limit, blocked, internal, other).
		// A module that leaves it out gets its Text classed by ClassOf. Text is then the raw detail; the owner reads the sentence of Explain.
		Class string `json:"class,omitempty"`
	}
	// ModelsAnswer is the models verb's answer: the provider's list, with words when it is the starting list only.
	ModelsAnswer struct {
		Models []ModelSpec `json:"models"`
		Text   string      `json:"text,omitempty"`
	}
	// ModelInfoAnswer is the model_info verb's answer: 0 = not known, with the reason in Problem.
	ModelInfoAnswer struct {
		ContextTokens   int    `json:"context_tokens"`
		MaxOutputTokens int    `json:"max_output_tokens"`
		Problem         string `json:"problem,omitempty"`
	}
)

// EnvVarFor is the environment variable a harness reads the key from, by sign-in kind (it was the broker's EnvNameFor): the Claude CLI's token or key, Pi's PROVIDER_API_KEY.
// "" for none. A new kind is a harness change and a line here: a release, not a module (design M3 §4.1).
func EnvVarFor(a AuthKind) string {
	switch a {
	case AuthAnthropicOAuth:
		return "CLAUDE_CODE_OAUTH_TOKEN"
	case AuthAnthropicKey:
		return "ANTHROPIC_API_KEY"
	case AuthBearer:
		return "PROVIDER_API_KEY"
	}
	return ""
}

// KeyViaBroker says whether a run's model key stays with the broker: the provider has a key and its sign-in kind is an Anthropic API key or a bearer key. Never the subscription token
// (anthropic_oauth): Anthropic bars intermediating claude.ai credentials (design M3), so a Max token is the run's own, as environment. Such a run is given a
// placeholder in that variable (ProxyDummy) and the broker's /model route as its base URL; the broker adds the real credential to each request. One rule for the grant, the run's
// environment and the role file.
func KeyViaBroker(a AuthKind, hasKey bool) bool {
	return hasKey && (a == AuthAnthropicKey || a == AuthBearer)
}

// TokenInContainer says whether a run of a provider with this sign-in holds the real credential in its container: the subscription token.
func TokenInContainer(a AuthKind) bool { return EnvVarFor(a) != "" && !KeyViaBroker(a, true) }

// ProxyPlaceholder is what a run is given in its key variable when the key stays with the broker: one plain string for every kind, shaped like no key, which the harnesses accept (they only
// check that a key is set) and which is worth nothing anywhere else.
const ProxyPlaceholder = "held-by-the-broker"

// PrivateAddressWords is the refusal of a provider module whose model is on a private address (design M3 §4.1, Q5).
const PrivateAddressWords = "A model on a private address needs the operator's private-ok.conf; see docs/install.md."

var (
	hostRe       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
	vaultFieldRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)
	moduleNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
	providerRe   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

// privateNets are the ranges the egress proxy refuses for every run before any per-run list (ops/squid/squid.conf: loopback, 10/8, 172.16/12, 192.168/16, the tailnet), plus
// link-local and the unspecified address.
var privateNets = func() []*net.IPNet {
	var out []*net.IPNet
	for _, c := range []string{"0.0.0.0/8", "127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16", "::1/128", "::/128", "fc00::/7", "fe80::/10"} {
		_, n, _ := net.ParseCIDR(c)
		out = append(out, n)
	}
	return out
}()

// PrivateIP reports whether an address is in the ranges the egress proxy refuses for every run (privateNets): the one list, which the broker's SSH tool holds its targets to as well.
func PrivateIP(ip net.IP) bool {
	for _, n := range privateNets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// PrivateHost reports whether a host name or address is one the egress proxy refuses for every run: a private, loopback or link-local address, or a name that only a local
// resolver answers (localhost, .local, .internal, .lan, .home.arpa, the tailnet's .ts.net). A public name that resolves to a private address is the proxy's to refuse.
func PrivateHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if ip := net.ParseIP(h); ip != nil {
		return PrivateIP(ip)
	}
	if h == "localhost" {
		return true
	}
	for _, s := range []string{".localhost", ".local", ".internal", ".lan", ".home.arpa", ".ts.net"} {
		if strings.HasSuffix(h, s) {
			return true
		}
	}
	return false
}

// TestBaseURL is the one address a test module may name: the seeded placeholder's, which the fake harness never calls.
const TestBaseURL = "http://127.0.0.1:1/placeholder"

// Validate holds a provider module's manifest to the contract (design M3 §4.1): the profile, a title, a wire the harnesses speak, a public https base URL (a test module may
// name the placeholder), at least one sign-in option with exactly one default, kinds from the closed vocabulary, egress hosts as public host names, and models with ids.
// verbOK says whether a verb belongs to the provider profile (pkg/connector's table). Each refusal is in words.
func (m ProviderManifest) Validate(verbOK func(string) bool) error {
	bad := func(f string, a ...any) error { return contract.Refuse(422, f, a...) }
	switch {
	case m.Profile != ProviderProfile:
		return bad("the manifest's profile is %q, not %q", m.Profile, ProviderProfile)
	case strings.TrimSpace(m.Title) == "":
		return bad(`a provider module needs a "title" (what the page shows, for example "OpenRouter")`)
	case m.Wire != "anthropic" && m.Wire != "openai":
		return bad(`"wire" is %q: a provider module speaks the anthropic or the openai wire (the harnesses speak those two)`, m.Wire)
	case len(m.Verbs) == 0 || !slices.Contains(m.Verbs, "manifest") || !slices.Contains(m.Verbs, "check"):
		return bad(`a provider module offers at least the verbs manifest and check`)
	}
	for _, v := range m.Verbs {
		if !verbOK(v) {
			return bad("offers %q, which is not a verb of the provider profile", v)
		}
	}
	if err := checkBaseURL(m.DefaultBaseURL, m.Test); err != nil {
		return err
	}
	if len(m.Auth) == 0 {
		return bad(`a provider module needs at least one sign-in option ("auth")`)
	}
	defaults, kinds := 0, map[AuthKind]bool{}
	for _, o := range m.Auth {
		switch {
		case !slices.Contains(AuthKinds, o.Kind):
			return bad("the sign-in kind %q is not one the harnesses accept (%v); a new kind is a harness change, a release, not a module", o.Kind, AuthKinds)
		case kinds[o.Kind]:
			return bad("the sign-in kind %s is offered twice", o.Kind)
		case strings.TrimSpace(o.Label) == "":
			return bad("the sign-in option %s needs a label", o.Kind)
		case o.Kind == AuthNone && o.VaultField != "":
			return bad("the sign-in option none takes no key, so it has no vault_field")
		case o.Kind != AuthNone && !vaultFieldRe.MatchString(o.VaultField):
			return bad("the sign-in option %s needs a vault_field (a field name such as oauth_token or api_key), not %q", o.Kind, o.VaultField)
		case o.Proxy != "never" && o.Proxy != "possible" && o.Proxy != "on":
			return bad(`the sign-in option %s: "proxy" is never, possible or on, not %q`, o.Kind, o.Proxy)
		case o.Check != "call" && o.Check != "format" && o.Check != "none":
			return bad(`the sign-in option %s: "check" is call, format or none, not %q`, o.Kind, o.Check)
		case o.Check == "format" && o.Pattern == "":
			return bad("the sign-in option %s checks the format only, so it needs a pattern", o.Kind)
		case o.Kind != AuthNone && strings.TrimSpace(o.HowTo) == "":
			return bad("the sign-in option %s needs how_to: where the owner gets the key, in a sentence", o.Kind)
		}
		if in := o.SignIn; in != nil {
			if o.Kind != AuthAnthropicOAuth || len(in.Hosts) == 0 || in.Model == "" || strings.ContainsAny(in.Model, " \t\n") || strings.HasPrefix(in.Model, "-") {
				return bad("the sign-in option %s: sign_in is for a subscription token (%s) only, and names its hosts and a model", o.Kind, AuthAnthropicOAuth)
			}
			if err := CheckEgressHosts(in.Hosts); err != nil {
				return err
			}
		}
		if o.Pattern != "" {
			if _, err := regexp.Compile(o.Pattern); err != nil {
				return bad("the sign-in option %s: the pattern does not compile: %v", o.Kind, err)
			}
		}
		kinds[o.Kind] = true
		if o.Default {
			defaults++
		}
	}
	if defaults != 1 {
		return bad("a provider module has exactly one default sign-in option; this one has %d", defaults)
	}
	if err := CheckEgressHosts(m.EgressHosts); err != nil {
		return err
	}
	if m.Test && len(m.EgressHosts) > 0 {
		return bad("a test module reaches nothing, so it names no egress hosts")
	}
	for _, s := range m.Models {
		if strings.TrimSpace(s.ID) == "" || strings.ContainsAny(s.ID, " \t\r\n") || s.ContextTokens < 0 || s.MaxOutputTokens < 0 {
			return bad("a model of the starting list needs an id with no spaces, and limits of 0 or more (%+v)", s)
		}
	}
	return nil
}

// checkBaseURL is the base-URL rule of a provider (module default or row): public https; a test module may name the placeholder only.
func checkBaseURL(raw string, test bool) error {
	if test {
		if raw != TestBaseURL {
			return contract.Refuse(422, "a test module's base URL is the placeholder %s, which the fake harness never calls", TestBaseURL)
		}
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return contract.Refuse(422, "the default_base_url %q is not a public https address (https://host/path)", raw)
	}
	if PrivateHost(u.Hostname()) {
		return contract.Refuse(422, "the default_base_url %s is on a private address. %s", raw, PrivateAddressWords)
	}
	return nil
}

// MaxEgressHosts is how many hosts a provider may name (migration 0728's check on providers.egress_hosts).
const MaxEgressHosts = 20

// CheckEgressHosts is the rule for the hosts a provider's runs may reach, wherever they come from (a module's manifest, an imported provider.json): at most MaxEgressHosts,
// each a host name (no scheme, port or path) and none a private address. The never list is the other half, held where it is read (Add, Check, the import, every run).
func CheckEgressHosts(hosts []string) error {
	if len(hosts) > MaxEgressHosts {
		return contract.Refuse(422, "a provider names %d egress hosts; at most %d", len(hosts), MaxEgressHosts)
	}
	for _, h := range hosts {
		if !hostRe.MatchString(h) {
			return contract.Refuse(422, "the egress host %q is not a host name (no scheme, port or path)", h)
		}
		if PrivateHost(h) {
			return contract.Refuse(422, "the egress host %s is a private address. %s", h, PrivateAddressWords)
		}
	}
	return nil
}

// DefaultAuth is the manifest's default sign-in option.
func (m ProviderManifest) DefaultAuth() AuthOption {
	for _, o := range m.Auth {
		if o.Default {
			return o
		}
	}
	return AuthOption{}
}

// AuthOption is the manifest's option of that kind.
func (m ProviderManifest) AuthOption(k AuthKind) (AuthOption, bool) {
	for _, o := range m.Auth {
		if o.Kind == k {
			return o, true
		}
	}
	return AuthOption{}, false
}

// Offers says whether the module lists the verb.
func (m ProviderManifest) Offers(verb string) bool { return slices.Contains(m.Verbs, verb) }

// Hosts is what a run of a provider must reach: the module's egress hosts and the base URL's host (design M3 §4.5).
func (m ProviderManifest) Hosts() []string { return hostsWith(m.EgressHosts, m.DefaultBaseURL) }

// NeverWords is the refusal of a provider whose host is on the never list (design M3 §4.5, MUST 4), at Add, at a Check and in the module list.
func NeverWords(module, host, entry string) string {
	on := host
	if !strings.EqualFold(strings.TrimSuffix(entry, "."), host) {
		on = host + " (the never list's " + entry + " covers it)"
	}
	return "The module " + module + " needs " + on + ", which is on the never list (Settings → Limits). Remove it from the list or choose another provider."
}

// DefaultProviderName is the name a new provider gets unless the owner types one: "<module>-<auth short>" (claude-max, claude-api), or the module's name alone when the
// module has one sign-in option (openrouter).
func DefaultProviderName(module string, m ProviderManifest, k AuthKind) string {
	if len(m.Auth) <= 1 {
		return module
	}
	short := map[AuthKind]string{AuthAnthropicOAuth: "max", AuthAnthropicKey: "api", AuthBearer: "key", AuthNone: "none"}[k]
	return module + "-" + short
}

// ValidateProviderName refuses a provider name the table and the vault path cannot take.
func ValidateProviderName(name string) error {
	if !providerRe.MatchString(name) || len(name) > 40 {
		return contract.Refuse(422, "The name %q cannot be used: lower-case letters, digits and single hyphens, up to 40 characters (for example claude-max).", name)
	}
	return nil
}

// ValidModuleName is the connector name rule (pkg/connector slugRe), for a module named on a form.
func ValidModuleName(name string) bool { return moduleNameRe.MatchString(name) }

// ProviderKey is the credential row of a provider's key: <mount>/providers/<name>, field of its sign-in option (ops/openbao/PATHS.md), named providers/<name>/<field>, class
// provider_key, shared (a provider is the agent's choice, not a project's).
func ProviderKey(mount, name, field string) Credential {
	return Credential{Name: "providers/" + name + "/" + field, Label: name, Class: ClassProviderKey, Vault: VaultRef{Mount: mount, Path: "providers/" + name, Field: field}}
}

// KeyWords says in plain words what the agent can do with a sign-in option's value (design M3 §4.4, D-7).
func (o AuthOption) KeyWords() string {
	switch {
	case o.Kind == AuthNone:
		return "No key: nothing is handed to the agent's container."
	case o.Kind == AuthAnthropicOAuth: // D-7: the Max subscription token, said plainly
		return "This token is handed to the agent's container when a run starts. The agent can read it. Anthropic does not allow it to be proxied, so this cannot change."
	}
	return "Paranoia's broker keeps this key and adds it to each request. The agent's container gets a placeholder, so the agent cannot read the key."
}
