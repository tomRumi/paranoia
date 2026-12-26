package integrations

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
)

// CodeHost is a registered instance of a code-profile connector: an address and a bot token (design M3 §5.2).
type CodeHost struct {
	ID            int64
	Name          string
	Module        string
	WebURL        string // what people open
	APIURL        string // what the module calls
	Bundled       bool   // the Forgejo the product install set up on this box
	HostConfig    HostConfig
	Token         *Credential // class tool, connector_only, global; nil = no token yet
	WebhookSecret *Credential // managed; nil = no webhook secret named
	Bot           string
	Scopes        []string // nil: the token's scopes are not readable (a fine-grained token)
	LastCheck     Check
	Projects      []Use    // the projects assigned to it (UseCodeHost uses, Href their settings)
	Hooked        []string // of those, the projects whose repository's webhook the last pick made or kept (projects.webhook_ok)
}

// HostConfig is a code module's manifest field host_config: which of its config keys holds the host's address and the repository, and which environment name gets the token.
// With it the broker builds a project's config from a host without knowing which host it is.
//
// The module also says, for the register form, what its kind is called (Title), which token to make (TokenHelp), the address of its one public instance when it has one
// (DefaultWebURL: an empty address on the form is that one), and how its API address follows from the address people open (APIURLFor). So every kind of host is described by
// its own module, and the product names none.
type HostConfig struct {
	URLKey    string `json:"url_key"`
	RepoKey   string `json:"repo_key"`
	TokenEnv  string `json:"token_env"`
	WebURLKey string `json:"web_url_key,omitempty"`
	Title     string `json:"title,omitempty"`      // the kind's name on pages ("Forgejo", "GitHub"); "" = the module's name
	TokenHelp string `json:"token_help,omitempty"` // which token of the bot account to make, in words
	// DefaultWebURL is the address of the kind's public instance (https://github.com); DefaultAPIURL its API address when that is another host (https://api.github.com).
	DefaultWebURL string `json:"default_web_url,omitempty"`
	DefaultAPIURL string `json:"default_api_url,omitempty"`
	// APIPath is appended to any other address to reach its API ("/api/v3" for a GitHub Enterprise server); "" = the API is at the address itself (Forgejo adds /api/v1 itself).
	APIPath string `json:"api_path,omitempty"`
	// BrowsePath is where people open a file of a repository, after the host's web address: {repo}, {branch} and {path} are filled ("/{repo}/src/branch/{branch}/{path}" on
	// Forgejo). "" = the kind names none: links go to the repository's page.
	BrowsePath string `json:"browse_path,omitempty"`
}

// FileURL is the page of path (relative to the repository's root) on branch of repo, at the host whose address people open is web: the module's BrowsePath filled, else the
// repository's page.
func (h HostConfig) FileURL(web, repo, branch, path string) string {
	web = strings.TrimRight(web, "/")
	if h.BrowsePath == "" {
		return web + "/" + repo
	}
	return web + strings.NewReplacer("{repo}", repo, "{branch}", branch, "{path}", path).Replace(h.BrowsePath)
}

// Kind is the kind's name on pages: the module's title, else its name.
func (h HostConfig) Kind(module string) string {
	if h.Title != "" {
		return h.Title
	}
	return module
}

// KindOf is a host's kind name on every page and message: the title its installed module gives now (mods: the module registry's listing), else the one kept from the
// host's registration, else the module's name. Every host check refreshes the stored host_config; the live title still serves a host never checked (a migrated row with no token yet).
func KindOf(mods []CodeHostModule, h CodeHost) string {
	for _, m := range mods {
		if m.Name == h.Module && m.Err == "" && m.HostConfig.Title != "" {
			return m.HostConfig.Title
		}
	}
	return h.HostConfig.Kind(h.Module)
}

// APIURLFor is the API address of a host at web (an address HostURL holds): the module's DefaultAPIURL for its public instance, else web with APIPath.
func (h HostConfig) APIURLFor(web string) string {
	if h.DefaultAPIURL != "" && web == strings.TrimRight(h.DefaultWebURL, "/") {
		return h.DefaultAPIURL
	}
	return web + h.APIPath
}

var (
	configKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	envNameRe   = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	hostNameRe  = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	repoRe      = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	branchRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)
	apiPathRe   = regexp.MustCompile(`^(/[A-Za-z0-9._-]+){1,4}$`)
	browseRe    = regexp.MustCompile(`^(/([A-Za-z0-9._-]+|\{repo\}|\{branch\}|\{path\}))+$`)
)

// Validate holds host_config: config key names, an environment name for the token, and the url and repo keys among the module's config keys.
func (h HostConfig) Validate(configKeys []string) error {
	switch {
	case !configKeyRe.MatchString(h.URLKey) || !configKeyRe.MatchString(h.RepoKey) || h.URLKey == h.RepoKey:
		return fmt.Errorf(`host_config must name two different config keys for the address (url_key) and the repository (repo_key)`)
	case !envNameRe.MatchString(h.TokenEnv) || h.TokenEnv == "PATH" || h.TokenEnv == "HOME" || strings.HasPrefix(h.TokenEnv, "LD_"):
		return fmt.Errorf(`host_config token_env must be an environment name (A-Z, 0-9, _), not %q`, h.TokenEnv)
	case h.WebURLKey != "" && !configKeyRe.MatchString(h.WebURLKey):
		return fmt.Errorf(`host_config web_url_key must be a config key name`)
	case !slices.Contains(configKeys, h.URLKey) || !slices.Contains(configKeys, h.RepoKey) || h.WebURLKey != "" && !slices.Contains(configKeys, h.WebURLKey):
		return fmt.Errorf(`host_config's url_key %q, repo_key %q and web_url_key must be among the module's config_keys`, h.URLKey, h.RepoKey)
	case len(h.Title) > 40 || strings.ContainsAny(h.Title, "<>\n") || len(h.TokenHelp) > 1000:
		return fmt.Errorf(`host_config title is at most 40 characters on one line, token_help at most 1000`)
	case h.APIPath != "" && !apiPathRe.MatchString(h.APIPath):
		return fmt.Errorf(`host_config api_path must be a path such as /api/v3, not %q`, h.APIPath)
	case h.BrowsePath != "" && (!browseRe.MatchString(h.BrowsePath) || !strings.Contains(h.BrowsePath, "{repo}") || !strings.HasSuffix(h.BrowsePath, "{path}")):
		return fmt.Errorf(`host_config browse_path must be a path with {repo} and ending in {path}, such as /{repo}/src/branch/{branch}/{path}, not %q`, h.BrowsePath)
	case h.DefaultAPIURL != "" && h.DefaultWebURL == "":
		return fmt.Errorf(`host_config default_api_url is the API of default_web_url, which it does not name`)
	}
	for _, u := range []string{h.DefaultWebURL, h.DefaultAPIURL} {
		if u == "" {
			continue
		}
		if got, err := HostURL(u); err != nil || got != strings.TrimRight(u, "/") {
			return fmt.Errorf(`host_config default addresses must be https://host[:port] with no path, not %q`, u)
		}
	}
	return nil
}

// CodeHostModule is an installed code-profile connector that can be registered as a host: it offers host_check and names host_config.
type CodeHostModule struct {
	Name       string
	HostConfig HostConfig
	Verbs      []string
	Test       bool
	Err        string // why its manifest could not be read; "" = it answered
}

// Offers says whether the module lists the verb.
func (m CodeHostModule) Offers(verb string) bool { return slices.Contains(m.Verbs, verb) }

// HostCheckAnswer is a module's host_check: whether the host answers with the token, who the bot is, the token's scopes (nil: not readable), and what is wrong, in words.
type HostCheckAnswer struct {
	OK         bool     `json:"ok"`
	APIVersion string   `json:"api_version"`
	BotLogin   string   `json:"bot_login"`
	Scopes     []string `json:"scopes"`
	Problems   []string `json:"problems"`
	Text       string   `json:"text"`
	Class      string   `json:"class,omitempty"` // as CheckAnswer.Class
	Lacks      []string `json:"lacks,omitempty"` // rights the token is missing on a host that otherwise works; empty: confirmed there; nil: the module cannot tell
}

var repoElemRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// RepoChoice is one repository the bot may push to (repo_list).
type RepoChoice struct {
	Repo          string `json:"repo"`
	Push          bool   `json:"push"`
	DefaultBranch string `json:"default_branch"`
}

// RepoListAnswer is a module's repo_list.
type RepoListAnswer struct {
	Repos []RepoChoice `json:"repos"`
	Text  string       `json:"text"`
}

// RepoCreateAnswer is a module's repo_create: the repository the bot made (owner/name as the host names it, its base branch), or why the host refused (ok false, in the host's
// words).
type RepoCreateAnswer struct {
	OK            bool   `json:"ok"`
	Repo          string `json:"repo"`
	Created       bool   `json:"created"`
	DefaultBranch string `json:"default_branch"`
	Detail        string `json:"detail"`
}

// ValidateRepoName holds the name of a repository to make: one path element, as the hosts name them (letters, digits, dash, underscore, dot), not . or .., at most 100.
func ValidateRepoName(name string) error {
	if name == "" || len(name) > 100 || name == "." || name == ".." || !repoElemRe.MatchString(name) {
		return contract.Refuse(422, "A repository's name is letters, digits, dashes, underscores and dots (no slash, no spaces), at most 100; %q is not. Give another name.", name)
	}
	return nil
}

// WebhookAnswer is a module's webhook: whether the repository's hook to Paranoia exists now, made by this call or kept, or why not (the project then stays poll-only).
type WebhookAnswer struct {
	OK      bool   `json:"ok"`
	Created bool   `json:"created"`
	ID      int64  `json:"id"`
	Detail  string `json:"detail"`
}

// The project's code-host state: a project assigned to a host (Host set) and its repository, or a project whose connector is configured by hand (Host "").
type ProjectCode struct {
	Project   Scope
	Connector string         // projects.connector ("" = none)
	Config    map[string]any // projects.connector_config as stored
	Host      string         // the code host's name; "" = configured by hand
	Repo      string         // projects.repo
	// Webhook is the last try at the repository's webhook (on a pick): nil = never tried, so the project is poll-only.
	Webhook *bool
	// WebhookText is that try's words.
	WebhookText string
}

// HandRepo is what a hand-made config of a module with host_config names: the address and the repository, and the secret it hands the token as ("" each when not named).
func (p ProjectCode) HandRepo(h HostConfig) (address, repo, token string) {
	address, _ = p.Config[h.URLKey].(string)
	repo, _ = p.Config[h.RepoKey].(string)
	if sec, ok := p.Config["secrets"].(map[string]any); ok {
		token, _ = sec[h.TokenEnv].(string)
	}
	return address, repo, token
}

// CodeHostToken is the credential row of a host's bot token: shared (the host is of no project), class tool, for connectors only, at <mount>/codehosts/<name>#token.
func CodeHostToken(mount, name string) Credential {
	return Credential{Name: "codehosts/" + name + "/token", Label: name + " bot token", Class: ClassTool, ConnectorOnly: true, Vault: VaultRef{Mount: mount, Path: "codehosts/" + name, Field: "token"}}
}

// WebhookSecretName is the credential row of the code host's webhook secret: the broker's own entry <mount>/services/forgejo-webhook, field secret (ops/openbao/PATHS.md),
// which the broker's webhook listener reads for each delivery. One secret for the box: one listener.
const WebhookSecretName = "services/forgejo-webhook/secret"

// WebhookSecret is that row: managed (Paranoia makes and rotates it; never offered in a picker).
func WebhookSecret(mount string) Credential {
	return Credential{Name: WebhookSecretName, Label: "code host webhook secret", Class: ClassManaged, Vault: VaultRef{Mount: mount, Path: "services/forgejo-webhook", Field: "secret"}}
}

// ValidateHostName holds a code host's name: the credential rule (lowercase words joined by dashes), at most 40.
func ValidateHostName(name string) error {
	if len(name) > 40 || !hostNameRe.MatchString(name) {
		return contract.Refuse(422, "A code host's name is lowercase letters and digits, words joined by dashes (for example forgejo or github-acme), at most 40; %q is not.", name)
	}
	return nil
}

// HostURL holds a host's address: http(s)://host[:port] with no path, query or user. A plain http address is only for a host on this box (loopback): a bot token must not
// cross a network in the clear.
func HostURL(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", contract.Refuse(422, "The address is the host's own, http(s)://host[:port] with no path (for example https://codeberg.org or http://127.0.0.1:3030); %q is not.", raw)
	}
	if u.Scheme == "http" && !loopbackHost(u.Hostname()) {
		return "", contract.Refuse(422, "%s is plain http on another machine: the bot token would cross the network in the clear. Use its https address.", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

func loopbackHost(h string) bool {
	return h == "localhost" || h == "::1" || strings.HasPrefix(h, "127.")
}

// ValidateRepo holds a repository's name on a host: owner/name.
func ValidateRepo(repo string) error {
	if !repoRe.MatchString(repo) || strings.Contains(repo, "..") {
		return contract.Refuse(422, "A repository is owner/name as the host spells it (for example acme/app); %q is not.", repo)
	}
	return nil
}

// ValidateBranch holds a base branch name ("" = the repository's default).
func ValidateBranch(b string) error {
	if b != "" && (!branchRe.MatchString(b) || strings.Contains(b, "..") || strings.HasSuffix(b, ".lock")) {
		return contract.Refuse(422, "%q cannot be a branch name.", b)
	}
	return nil
}

// HostKeys are the config keys a host fills for a project (host_config's address and repository) and the secrets map: what EffectiveConfig takes from the host, not the row.
func (h HostConfig) HostKeys() []string {
	keys := []string{h.URLKey, h.RepoKey, "secrets"}
	if h.WebURLKey != "" {
		keys = append(keys, h.WebURLKey)
	}
	return keys
}

// EffectiveConfig is the one rule of a host-assigned project's connector call (design M3 §5.3): the row's own keys (base, required workflows, the timeout) with the host's
// address and the project's repository filled in, and the host's token as the one secret. The keys the row keeps for a rollback (the old address, repository and secrets)
// are not read. The token's name is "" when the host has none yet.
func EffectiveConfig(h CodeHost, repo string, rowCfg map[string]any) (cfg map[string]any, secrets map[string]string) {
	cfg = map[string]any{}
	for k, v := range rowCfg {
		cfg[k] = v
	}
	for _, k := range h.HostConfig.HostKeys() {
		delete(cfg, k)
	}
	cfg[h.HostConfig.URLKey], cfg[h.HostConfig.RepoKey] = h.APIURL, repo
	if h.HostConfig.WebURLKey != "" {
		cfg[h.HostConfig.WebURLKey] = h.WebURL
	}
	secrets = map[string]string{}
	if h.Token != nil {
		secrets[h.HostConfig.TokenEnv] = h.Token.Name
	}
	return cfg, secrets
}

// KeptForRollback is the connector_config an assignment writes (design M3 §5.2, the 0730 rollback caveat): the row's keys are kept as they are (a hand-made config stays whole,
// so the binary before this one still finds it), the base branch is set when one is picked, and the host keys the row does not have yet are filled from the host: its address,
// the repository and the token's name. So a previous binary, which does not read code_host_id, finds a working config either way.
func KeptForRollback(h CodeHost, repo, base string, rowCfg map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range rowCfg {
		out[k] = v
	}
	if base != "" {
		out["base"] = base
	}
	if _, ok := out[h.HostConfig.URLKey]; !ok {
		out[h.HostConfig.URLKey] = h.APIURL
	}
	if _, ok := out[h.HostConfig.RepoKey]; !ok {
		out[h.HostConfig.RepoKey] = repo
	}
	if _, ok := out[h.HostConfig.WebURLKey]; h.HostConfig.WebURLKey != "" && !ok {
		out[h.HostConfig.WebURLKey] = h.WebURL
	}
	sec, _ := out["secrets"].(map[string]any)
	if _, has := sec[h.HostConfig.TokenEnv]; !has && h.Token != nil {
		ns := map[string]any{}
		for k, v := range sec {
			ns[k] = v
		}
		ns[h.HostConfig.TokenEnv] = h.Token.Name
		out["secrets"] = ns
	}
	return out
}

// ProjectRepo is the repository a project picks on a code host.
type ProjectRepo struct {
	Host, Repo, Base string
}
