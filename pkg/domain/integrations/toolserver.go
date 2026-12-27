package integrations

import (
	"net/url"
	"regexp"
	"strings"

	"agent_orchestrator/pkg/contract"
)

// The two kinds of tool server.
const (
	TransportHTTP  = "http"  // reached by Paranoia's broker, which adds the credential to each call
	TransportStdio = "stdio" // started inside the run's container by the harness; the image must carry the program
)

// The ways the broker signs in to an HTTP tool server (ToolAuth.Kind).
const (
	SignInNone     = "none"
	SignInToken    = "fixed"    // one tool credential, presented as a bearer token
	SignInBasic    = "basic"    // a user name and a password, two tool credentials
	SignInTemplate = "template" // one managed token per project and agent (migration 0101: the memory servers)
	// SignInOAuthRefresh: the broker trades a refresh token for an access token and presents that as the bearer. Cred names the refresh_token field of one credential; the token URL,
	// client id and client secret are the other fields of the same credential (pkg/broker oauthrefresh.go).
	SignInOAuthRefresh = "oauth_refresh"
	// SignInSSHKey: the sign-in of the built-in SSH server (BuiltinSSH). Cred names the private_key field of one credential; its known_hosts field holds the hosts the key may be used on.
	SignInSSHKey = "ssh_key"
)

// BuiltinSSH is the address of the tool server the broker serves itself: `run` a command on a host over SSH, with the key and known_hosts of the credential. It is an HTTP-kind row (the
// same grants, classes, history and tool_calls as any server) whose address names no network endpoint.
const BuiltinSSH = "builtin://ssh"

// The fields a credential must carry for the sign-in kinds that read more than one of them.
const (
	OAuthRefreshField = "refresh_token"
	SSHKeyField       = "private_key"
)

// ToolServer is an MCP server runs can be given (a row of ao.mcp_servers).
type ToolServer struct {
	ID        int64
	Name      string
	Transport string   // http | stdio
	URL       string   // http: as the broker reaches it
	Command   []string // stdio: started inside the run's container
	Scope     Scope    // global, or one project's own (migration 0727)
	Auth      ToolAuth
	Tools     []string          // shown to the run; none = all
	Classes   map[string]string // tool -> read | write | dangerous, for the tools the server was seen to offer
	AllRuns   bool              // every run gets it (memory)
	Keeps     bool              // the server keeps what it is sent: a call carrying a run's secret is refused
	Note      string            // the one line a run is told about it
	// Commands: an SSH server's list of allowed commands (sshlist.go); none = any command.
	Commands   []string
	OwnerAgent string // the agent whose own server it is (the deputy-owner's deputy_tools): granted to that agent only
	Seeded     bool   // written by the seed and by no person since
	By         string // who saved it last: a person's name, or "seed"
	LastCheck  Check
	UsedBy     []Use
}

// ToolAuth is how the broker signs in to a tool server. Cred and User are credential names (secret_refs.name).
type ToolAuth struct {
	Kind  string // none | fixed | basic | template | oauth_refresh | ssh_key
	Cred  string // fixed: the token; basic: the password
	User  string // basic: the user name
	Path  string // template: the vault path pattern of the managed rows, with {project} and {agent}
	Field string
	// oauth_refresh: where the owner's browser is sent to connect (the provider's authorization page) and what it is asked for (scopes, separated by spaces). Settings of the server, kept on
	// its row; the client id, secret, token URL and refresh token are fields of the credential, in the vault.
	AuthURL, Scopes string
}

// The uses of a tool server that hold it: it cannot be removed while one of them names it.
const (
	UseEnvironment UseKind = "environment" // the current version of an environment lists it
	UseSlot        UseKind = "slot"        // a project's slot names it (env_versions.slots of its env)
	UseLiveRun     UseKind = "live_run"    // a run that is going was started with an environment version that lists it
)

// ProjectRuns says whether the use is a project's runs getting the server (its environment lists it, its slot names it, or it is the project's target). Narrowing a server to one project, or
// giving it a credential another project may not have, is refused while another project's runs get it: this is the one list of those uses, so a new kind of use is added here once.
func (u Use) ProjectRuns() bool {
	return u.Kind == UseEnvironment || u.Kind == UseSlot || u.Kind == UseTarget
}

var (
	toolNameRe    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	placeholderRe = regexp.MustCompile(`\{[^}]*\}`)
)

// CheckToolServerName is the one rule for a server's name: the page, `ao mcp add` and the seed's mcp.json hold it alike (agents see mcp__<name>__<tool>).
func CheckToolServerName(name string) error {
	if !toolNameRe.MatchString(name) || name == "factory" {
		return contract.Refuse(422, "The name %q must be lower case letters, digits and underscores, starting with a letter, at most 40 characters (agents see it as mcp__<name>__<tool>); \"factory\" is taken.", name)
	}
	if name == "new" {
		return contract.Refuse(422, "The name \"new\" is taken by the page that adds a tool server; pick another.")
	}
	return nil
}

// ToolClasses is the closed set of a tool's class: read (a read-only run may call it too), write, dangerous (only where the environment allows dangerous tools).
var ToolClasses = []string{"read", "write", "dangerous"}

func isToolClass(c string) bool { return c == "read" || c == "write" || c == "dangerous" }

// Validate says in words what is wrong with a server, or nil. It needs no database: the credentials' existence and scope are the service's.
func (s ToolServer) Validate() error {
	if err := CheckToolServerName(s.Name); err != nil {
		return err
	}
	if err := s.validateKind(); err != nil {
		return err
	}
	if s.AllRuns && !s.Scope.Global() {
		return contract.Refuse(422, "A server every run gets is used by every project; set its scope to All projects, or untick \"Every run gets it\".")
	}
	for _, t := range s.Tools {
		if strings.TrimSpace(t) == "" || strings.ContainsAny(t, " \t\n,") {
			return contract.Refuse(422, "The tool name %q is not a tool name; list one name per line.", t)
		}
	}
	for t, c := range s.Classes {
		if !isToolClass(c) {
			return contract.Refuse(422, "The class %q of the tool %q is none of read, write, dangerous.", c, t)
		}
	}
	if s.Transport == TransportStdio {
		return nil
	}
	if (s.URL == BuiltinSSH) != (s.Auth.Kind == SignInSSHKey) {
		return contract.Refuse(422, "The SSH server (address %s) signs in with an SSH key, and an SSH key is for that server alone.", BuiltinSSH)
	}
	return s.Auth.validate()
}

// Builtin says the server is one the broker serves itself (BuiltinSSH), not a network endpoint.
func (s ToolServer) Builtin() bool { return s.Transport == TransportHTTP && s.URL == BuiltinSSH }

// validateKind holds the address or the command to the kind of server.
func (s ToolServer) validateKind() error {
	bad := func(f string, a ...any) error { return contract.Refuse(422, f, a...) }
	switch s.Transport {
	case TransportHTTP:
		if s.URL == BuiltinSSH {
			break
		}
		if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return bad("The address %q must be an http:// or https:// URL, the MCP endpoint as the broker reaches it.", s.URL)
		}
		if len(s.Command) > 0 {
			return bad("An HTTP server has an address, not a command.")
		}
	case TransportStdio:
		if len(s.Command) == 0 {
			return bad("A server started inside the run needs its command: the program and its arguments, one per line.")
		}
		for _, a := range s.Command {
			if strings.TrimSpace(a) == "" || strings.ContainsAny(a, "\n\r\x00") {
				return bad("The command has an empty or broken argument; write one argument per line.")
			}
		}
		if s.URL != "" {
			return bad("A server started inside the run has a command, not an address.")
		}
		if s.Auth.Kind != "" && s.Auth.Kind != SignInNone {
			return bad("A server started inside the run gets no credential from Paranoia: a program in the container that needs one reads a secret file of the environment (Credentials, class Secret file).")
		}
		if s.AllRuns {
			return bad("\"Every run gets it\" is for HTTP servers: a server started inside the run is given to the runs of environments that list it and whose image carries the program.")
		}
	default:
		return bad("Pick the kind of server: HTTP (reached by Paranoia) or started inside the run.")
	}
	return nil
}

// validate holds an HTTP server's sign-in to its kind.
func (a ToolAuth) validate() error {
	bad := func(f string, x ...any) error { return contract.Refuse(422, f, x...) }
	if (a.AuthURL != "" || a.Scopes != "") && a.Kind != SignInOAuthRefresh {
		return bad("An authorization URL and scopes belong to sign-in OAuth refresh token alone.")
	}
	switch a.Kind {
	case "", SignInNone:
		if a.Cred != "" || a.User != "" || a.Path != "" {
			return bad("Sign-in None takes no credential; pick Token or User and password.")
		}
	case SignInToken:
		if a.Cred == "" {
			return bad("Sign-in Token needs the credential that holds the token.")
		}
		if brokerField(a.Cred) || brokerField(a.User) {
			return bad(brokerFieldWords)
		}
		if a.User != "" || a.Path != "" {
			return bad("A user name goes with sign-in User and password; pick that, or leave the user name empty.")
		}
	case SignInBasic:
		if brokerField(a.Cred) || brokerField(a.User) {
			return bad(brokerFieldWords)
		}
		if a.Cred == "" || a.User == "" {
			return bad("Sign-in User and password needs both credentials: the one that holds the user name and the one that holds the password.")
		}
		if a.Path != "" {
			return bad("Give one credential: a named one or a template, not both.")
		}
	case SignInTemplate:
		if a.Path == "" || a.Field == "" {
			return bad("A credential template needs both the vault path and the field.")
		}
		if a.Cred != "" || a.User != "" {
			return bad("Give one credential: either a named one or a template, not both.")
		}
		if !strings.Contains(a.Path, "/") {
			return bad("The vault path %q must be <mount>/<path>.", a.Path)
		}
		for _, p := range placeholderRe.FindAllString(a.Path+a.Field, -1) {
			if p != "{project}" && p != "{agent}" {
				return bad("The template holds %s; only {project} and {agent} are filled in.", p)
			}
		}
	case SignInOAuthRefresh, SignInSSHKey:
		return a.validateField(bad)
	default:
		return bad("The sign-in %q is none of none, token, user and password, OAuth refresh token.", a.Kind)
	}
	return nil
}

// The fields only the broker may use (the OAuth client secret and refresh token, the SSH private key). The class of the credential is the rule (ClassBroker, held by the service and again
// when the broker signs in); this is the same rule on the field's name, so a save that names such a field as a token or a password is refused without a database.
func brokerField(ref string) bool {
	for _, f := range []string{"/client_secret", "/" + OAuthRefreshField, "/" + SSHKeyField} {
		if strings.HasSuffix(ref, f) {
			return true
		}
	}
	return false
}

const brokerFieldWords = "That credential field is used by the broker's own OAuth refresh-token or SSH sign-in; it is not a token or a password to present to a server."

// validateField holds the sign-ins that read several fields of one credential: it names the one field the kind is found by, and nothing else.
func (a ToolAuth) validateField(bad func(string, ...any) error) error {
	if u, err := url.Parse(a.AuthURL); a.AuthURL != "" && (err != nil || u.Scheme != "https" || u.Host == "") {
		return bad("The authorization URL %q must be an https:// address, the provider's authorization page.", a.AuthURL)
	}
	want, what := OAuthRefreshField, "OAuth refresh token"
	if a.Kind == SignInSSHKey {
		want, what = SSHKeyField, "SSH key"
	}
	if a.Cred == "" || !strings.HasSuffix(a.Cred, "/"+want) {
		return bad("Sign-in %s needs the credential's %s field (a credential with the fields %s).", what, want, map[string]string{
			SignInOAuthRefresh: "token_url, client_id, client_secret and refresh_token", SignInSSHKey: "private_key and known_hosts"}[a.Kind])
	}
	if a.User != "" || a.Path != "" {
		return bad("Sign-in %s takes the one credential, no user name and no template.", what)
	}
	return nil
}

// BrokerSignIn says the kind signs in with a broker login (class Broker): the kinds that read several fields of one credential, whose secrets only the broker uses. Every other kind takes a
// tool credential, and a broker login is refused there: a client secret or a private key must never be presented to a server as a bearer token.
func (a ToolAuth) BrokerSignIn() bool { return a.Kind == SignInOAuthRefresh || a.Kind == SignInSSHKey }

// Credentials are the names of the credentials the server's sign-in names (none for a template: its managed rows are resolved per run).
func (a ToolAuth) Credentials() []string {
	var out []string
	for _, n := range []string{a.Cred, a.User} {
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

// Kind is the server's kind in words, as the list shows it.
func (s ToolServer) KindWords() string {
	if s.Transport == TransportStdio {
		return "Started inside the run (stdio)"
	}
	if s.Builtin() {
		return "SSH · run by Paranoia's broker"
	}
	return "HTTP · reached by Paranoia's broker"
}

// ScopeWords is the server's scope in words.
func (s ToolServer) ScopeWords() string {
	if s.Scope.Global() {
		return "All projects"
	}
	return "Only " + s.Scope.Project
}

// SignInWords is how the broker signs in, in words.
func (s ToolServer) SignInWords() string {
	if s.Transport == TransportStdio {
		return "none from Paranoia (a program in the container reads a secret file if it needs one)"
	}
	switch s.Auth.Kind {
	case SignInToken:
		return "token: credential " + CredentialWords(s.Auth.Cred)
	case SignInBasic:
		return "user and password: credential " + CredentialWords(s.Auth.Cred) + " (user " + CredentialWords(s.Auth.User) + ")"
	case SignInTemplate:
		return "one token per project and agent (managed)"
	case SignInOAuthRefresh:
		return "OAuth refresh token: credential " + CredentialWords(s.Auth.Cred)
	case SignInSSHKey:
		return "SSH key: credential " + CredentialWords(s.Auth.Cred)
	}
	return "none"
}

// Address is the address, or the command as one line.
func (s ToolServer) Address() string {
	if s.Transport == TransportStdio {
		return strings.Join(s.Command, " ")
	}
	if s.Builtin() {
		return "built into the broker"
	}
	return s.URL
}

// Fixed reports whether the server is given by a rule of its own, not by a tick on an environment: every run's (memory) or an agent's own (deputy_tools). A picker shows it as a
// line, never as a box to tick (pkg/domain/environment Compose: the agent's own is never granted through an environment, every run gets an all_runs one anyway).
func (s ToolServer) Fixed() bool {
	return (s.AllRuns && s.Transport == TransportHTTP) || s.OwnerAgent != ""
}

// ToolServerSave is a write of a server. A person's save says every field of the page. The seed and `ao mcp add` say less: what they leave unsaid stays as the row has it.
type ToolServerSave struct {
	Server ToolServer
	By     int64
	Person bool // a person's save: the row is theirs from then on, and the seed leaves it as it is (0102). The seed's: only a row no person saved since is replaced.
	// KeepScope: the scope is not said (the seed, `ao mcp add`): an existing row keeps its own; a new one gets the scope its credential's folder gives it (0727's trigger).
	KeepScope bool
	// KeepScheme: how the credential is presented is not said (`ao mcp add`): the row keeps its scheme and its basic user name; a new row is bearer.
	KeepScheme bool
	// SetCommands: the list is said, and Server.Commands replaces what the row has (none = any command). Only the owner's page and the copy of a listed server set it.
	SetCommands bool
	// ToolClass classes the listed Tools all at once (the seed's and `ao mcp add`'s way): read, write or dangerous; "" touches no class (the page: its per-tool Classes are its control).
	ToolClass string
	// ROStrategy and RequireTools: "" and nil leave a row's own (a new row: gateway_allowlist, none). The page does not carry them.
	ROStrategy   string
	RequireTools []string
}

// Validate is the server's rule plus the write's own fields.
func (w ToolServerSave) Validate() error {
	if err := w.Server.Validate(); err != nil {
		return err
	}
	if w.ToolClass != "" && !isToolClass(w.ToolClass) {
		return contract.Refuse(422, "The tool class %q is none of read, write, dangerous.", w.ToolClass)
	}
	switch w.ROStrategy {
	case "", "source_credential", "gateway_allowlist", "no_writes":
	default:
		return contract.Refuse(422, "The read-only strategy %q is unknown.", w.ROStrategy)
	}
	return nil
}

// ToolPicker is what an environment's picker shows for one project: the servers it may tick, and the ones every run or one agent gets by their own rule, shown as lines.
type ToolPicker struct {
	Offered []ToolServer // global ones and the project's own, that are given by a tick
	Always  []ToolServer // every run gets them (memory)
	Owned   []ToolServer // an agent's own (deputy_tools)
}

// Offers reports whether the picker offers the server of that id to be ticked.
func (p ToolPicker) Offers(id int64) bool {
	for _, s := range p.Offered {
		if s.ID == id {
			return true
		}
	}
	return false
}

// OfferedTo is the picker's rule for one server and one project ("" = no project, the template): a tick for a server that no rule of its own gives (Fixed), of every
// project or of that project. A server is offered by its own scope, never hidden because another project's slot names it.
func OfferedTo(s ToolServer, project string) bool {
	return !s.Fixed() && (s.Scope.Global() || (project != "" && s.Scope.Project == project))
}

// PickerOf sorts every server into the picker of one project: the one rule the store and the in-memory fake both apply.
func PickerOf(all []ToolServer, project string) ToolPicker {
	var p ToolPicker
	for _, s := range all {
		switch {
		case s.OwnerAgent != "":
			p.Owned = append(p.Owned, s)
		case s.Fixed():
			p.Always = append(p.Always, s)
		case OfferedTo(s, project):
			p.Offered = append(p.Offered, s)
		}
	}
	return p
}

// CredentialWords is the name of a credential for an owner, from the reference of one of its fields (credentials/<name>/<field>, projects/<slug>/<name>/<field>): the name, and
// the field when it is not "value". The vault's path is never what an owner reads.
func CredentialWords(ref string) string {
	parts := strings.Split(ref, "/")
	field := ""
	if f := parts[len(parts)-1]; f != "value" {
		field = " (" + f + ")"
	}
	switch {
	case len(parts) == 3 && parts[0] == "credentials":
		return parts[1] + field
	case len(parts) == 4 && parts[0] == "projects":
		return parts[2] + field
	}
	return ref
}
