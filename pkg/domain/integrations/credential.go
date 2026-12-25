package integrations

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
)

// CredentialClass says where a credential's value goes, and so who can read it.
type CredentialClass string

// The classes (design M3 §3.1). A credential has exactly one.
const (
	ClassTool        CredentialClass = "tool"         // the broker adds it to a call; the agent never sees it
	ClassProviderKey CredentialClass = "provider_key" // an environment variable of the run's container; the agent can read it
	ClassFile        CredentialClass = "file"         // a file /run/secrets/<name> inside runs; the agent can read it
	ClassManaged     CredentialClass = "managed"      // made and rotated by Paranoia; never offered in a picker
	// ClassBroker: a login only Paranoia's broker uses, for an OAuth refresh-token sign-in or the SSH tool; its fields (client secret, refresh token, private key) are never added to a plain
	// call, never given to a run, and a tool server signs in with one only by those two kinds (ToolAuth.BrokerSignIn).
	ClassBroker CredentialClass = "broker"
)

// VaultRef is where a credential's value lives in the vault.
type VaultRef struct {
	Mount, Path, Field string
}

// ValueMeta is what is known about a value without reading it.
type ValueMeta struct {
	Version    int // 0: no value yet
	UpdatedAt  time.Time
	LastUsedAt time.Time
	LastUsedBy string
}

// Credential is a named secret Paranoia holds in the vault (a secret_refs row).
type Credential struct {
	ID            int64
	Name          string
	Label         string // what pages show; defaults to Name
	Scope         Scope
	Class         CredentialClass
	ConnectorOnly bool  // a tool credential only a connector or code host gets
	SessionChat   int64 // a login typed for one chat session (secret_refs.session_chat): only that session's grant reads it
	Vault         VaultRef
	Value         ValueMeta
	UsedBy        []Use
}

// ReachesAgent reports whether the agent can read the value.
func (c Credential) ReachesAgent() bool {
	return c.Class == ClassProviderKey || c.Class == ClassFile
}

// Words says in plain words where the class's value goes and who can read it: the text every page shows beside a credential (design M3 §3.4).
func (c CredentialClass) Words() string {
	switch c {
	case ClassTool:
		return "Paranoia adds it to calls to a tool or code host. Agents never see it."
	case ClassProviderKey:
		return "A model provider's sign-in. An API key stays with Paranoia's broker and the agent's container gets a placeholder. A subscription token is handed to the container, where the agent can read it."
	case ClassFile:
		return "A file at /run/secrets/NAME in every run of the project. The agent and its tools can read it."
	case ClassManaged:
		return "Made and rotated by Paranoia itself (memory tokens, listings). Never offered in a picker."
	case ClassBroker:
		return "Used by Paranoia's broker for an OAuth refresh-token sign-in or SSH. Never added to a plain call, never given to an agent or a run."
	}
	return "unknown class"
}

// Title is the class's short name on pages.
func (c CredentialClass) Title() string {
	switch c {
	case ClassTool:
		return "Tool"
	case ClassProviderKey:
		return "Provider key"
	case ClassFile:
		return "Secret file"
	case ClassManaged:
		return "Managed"
	case ClassBroker:
		return "Broker login"
	}
	return string(c)
}

// CredentialClasses is the closed set, in the order pages list them (the CHECK of ao.secret_refs.kind).
var CredentialClasses = []CredentialClass{ClassTool, ClassBroker, ClassProviderKey, ClassFile, ClassManaged}

// FullPath is the vault entry as ao.secret_refs.bao_path stores it: mount/path.
func (v VaultRef) FullPath() string { return v.Mount + "/" + v.Path }

// SplitVaultPath reads a bao_path (mount/path) into its mount and path.
func SplitVaultPath(full string) (mount, path string, err error) {
	m, p, ok := strings.Cut(full, "/")
	if !ok || m == "" || p == "" {
		return "", "", fmt.Errorf("the vault path %q has no mount/path form", full)
	}
	return m, p, nil
}

// ProjectOfVault is the slug of the project whose own folder holds the entry (projects/<slug>/...), "" for a shared entry: the existing flat rule (ops/openbao/PATHS.md).
func ProjectOfVault(v VaultRef) string {
	if v.Mount != "projects" {
		return ""
	}
	owner, _, _ := strings.Cut(v.Path, "/")
	return owner
}

// CredentialAllowed is the one rule of which secret a call may be handed (it was the broker's lookupRef, grant.go): a connector_only credential only to a connector (or code host),
// and one under projects/<slug>/ only to that project. project "" is a call of no project, which gets shared credentials only. The broker, every picker and every save call it.
func CredentialAllowed(c Credential, project string, forConnector bool) error {
	if c.SessionChat != 0 {
		return fmt.Errorf("the secret %s was typed for one chat session only", c.Name)
	}
	if c.ConnectorOnly && !forConnector {
		return fmt.Errorf("the secret %s is marked for the connector only and is never given to a run", c.Name)
	}
	if owner := ProjectOfVault(c.Vault); c.Vault.Mount == "projects" && owner != project {
		if project == "" {
			return fmt.Errorf("the secret %s belongs to project %q, and this run is of no project, so it is given shared secrets only (outside projects/)", c.Name, owner)
		}
		return fmt.Errorf("the secret %s belongs to project %q, and this call is of project %q; secrets belong to one project (projects/<slug>/...), so give %q its own on its Secrets tab", c.Name, owner, project, project)
	}
	return nil
}

// ManagedVaultPath reports whether a bao_path is one Paranoia makes and rotates itself: memory tokens, a project's expected-keys listing, the services' own secrets. The same rule
// as migration 0725's backfill and its insert trigger (SQL: bao_path ~ '^[^/]+/(memory|services)/' outside projects/, or ^projects/[^/]+/expected-keys$).
func ManagedVaultPath(full string) bool {
	m, p, err := SplitVaultPath(full)
	if err != nil {
		return false
	}
	if m == "projects" {
		slug, rest, _ := strings.Cut(p, "/")
		return slug != "" && rest == "expected-keys"
	}
	return strings.HasPrefix(p, "memory/") || strings.HasPrefix(p, "services/")
}

// For is the use a picker offers credentials to: what will use the credential, and for which project ("" = of no project, e.g. the template environment).
type For struct {
	Use     UseKind
	Project string
}

// ClassFor is the one class a use takes: a credential is offered only to uses of its own class, so a row cannot quietly gain a second one (design M3 §3.1).
func ClassFor(u UseKind) CredentialClass {
	switch u {
	case UseProvider:
		return ClassProviderKey
	case UseEnvFile:
		return ClassFile
	}
	return ClassTool
}

// forConnector is whether the use is a call Paranoia itself makes outside any run, which may get a connector_only credential: a connector's, a code host's, and the app's own
// fetch of a skill source (one git call; the token is never in a run, design M3 §6.2).
func (f For) forConnector() bool {
	return f.Use == UseConnector || f.Use == UseCodeHost || f.Use == UseSkillSource
}

// Offered reports whether a picker for f offers c, and if not, why in words: never a managed one, only its own class, and only what CredentialAllowed lets the project have.
func Offered(c Credential, f For) error {
	if c.Class == ClassManaged {
		return fmt.Errorf("%s is made and rotated by Paranoia itself and cannot be picked", c.Name)
	}
	if want := ClassFor(f.Use); c.Class != want && !(f.Use == UseToolServer && c.Class == ClassBroker) { // a tool server's sign-in is a tool credential, or a broker login for the two broker kinds (the service holds each kind to its class)
		return fmt.Errorf("%s is a %s credential (%s) and this place takes a %s credential (%s); make a second credential with its own name for this use (Credentials, Duplicate as…)",
			c.Name, strings.ToLower(c.Class.Title()), c.Class.Words(), strings.ToLower(want.Title()), want.Words())
	}
	return CredentialAllowed(c, f.Project, f.forConnector())
}

var (
	credentialNameRe  = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	credentialFieldRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)
)

// MaxFields bounds the fields of one credential (username and password, a key and its known_hosts, ...).
const MaxFields = 8

// NewCredential is what the owner asks for on the Credentials page: a name, a scope, a class, its fields, and the connector-only mark.
type NewCredential struct {
	Name          string
	Scope         Scope
	Class         CredentialClass
	Fields        []string
	ConnectorOnly bool
	GlobalMount   string // the vault mount of shared credentials (AO_BAO_MOUNT, agent_orchestrator by default)
}

// Validate refuses what cannot be declared, in words the page shows.
func (n NewCredential) Validate() error {
	switch {
	case !credentialNameRe.MatchString(n.Name) || len(n.Name) > 40:
		return contract.Refuse(422, "The name %q cannot be used: lower-case letters, digits and single hyphens, up to 40 characters (for example browser-admin). The vault folder is flat, so no slashes.", n.Name)
	case n.Name == "expected-keys":
		return contract.Refuse(422, "The name expected-keys is the product's own listing of the keys a project should hold; pick another name.")
	case n.Class == ClassProviderKey:
		return contract.Refuse(422, "A provider key is made on its model provider's page, not here.")
	case n.Class == ClassManaged:
		return contract.Refuse(422, "Paranoia makes its own credentials; a managed credential cannot be added by hand.")
	case n.Class != ClassTool && n.Class != ClassFile && n.Class != ClassBroker:
		return contract.Refuse(422, "Pick what the credential is for: Tool (agents never see it), Broker login (OAuth refresh token or SSH key, only the broker uses it) or Secret file (the agent can read it).")
	case n.ConnectorOnly && n.Class != ClassTool:
		return contract.Refuse(422, "Only a tool credential can be for connectors and code hosts only: a secret file is in every run, so the agent can read it.")
	case len(n.Fields) == 0:
		return contract.Refuse(422, "A credential needs at least one field.")
	case len(n.Fields) > MaxFields:
		return contract.Refuse(422, "A credential has at most %d fields; split this one into two credentials.", MaxFields)
	case n.Scope.Global() && n.GlobalMount == "":
		return contract.Refuse(500, "no vault mount is configured for shared credentials")
	}
	seen := map[string]bool{}
	for _, f := range n.Fields {
		if !credentialFieldRe.MatchString(f) {
			return contract.Refuse(422, "The field name %q cannot be used: a field name starts with a lower-case letter and has only lower-case letters, digits and underscores (for example username, password, private_key).", f)
		}
		if seen[f] {
			return contract.Refuse(422, "The field %s is named twice.", f)
		}
		seen[f] = true
		if len(n.Vault().FullPath())+1+len(f) > 100 {
			return contract.Refuse(422, "The name is too long for the vault: path, name and field together may be at most 100 characters.")
		}
	}
	return nil
}

// Vault is where the credential lives: a project's under projects/<slug>/<name>, a shared one under <mount>/credentials/<name> (flat by rule, ops/openbao/PATHS.md).
func (n NewCredential) Vault() VaultRef {
	if n.Scope.Global() {
		return VaultRef{Mount: n.GlobalMount, Path: "credentials/" + n.Name}
	}
	return VaultRef{Mount: "projects", Path: n.Scope.Project + "/" + n.Name}
}

// Rows are the secret_refs rows the declaration makes, one per field. A project's row is named projects/<slug>/<name>/<field> (the existing spelling); a shared one
// credentials/<name>/<field> (as memory/<ns>/<field> is).
func (n NewCredential) Rows() []Credential {
	v := n.Vault()
	prefix := "credentials/" + n.Name + "/"
	if !n.Scope.Global() {
		prefix = v.FullPath() + "/"
	}
	out := make([]Credential, 0, len(n.Fields))
	for _, f := range n.Fields {
		fv := v
		fv.Field = f
		out = append(out, Credential{Name: prefix + f, Label: n.Name, Scope: n.Scope, Class: n.Class, ConnectorOnly: n.ConnectorOnly, Vault: fv})
	}
	return out
}

// DisplayName is the credential's name on pages: its label, and the field when the entry has more than one.
func (c Credential) DisplayName() string {
	if c.Label == "" {
		return c.Name
	}
	return c.Label
}
