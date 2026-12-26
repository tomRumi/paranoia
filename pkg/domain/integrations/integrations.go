// Package integrations is the domain of Paranoia's integrations: credentials, model providers, code hosts, skill sources and tool servers
// (design v3 M3). It holds their types, their pure rules and the repository ports the store and the in-memory fakes implement. It imports
// only the standard library and pkg/contract.
package integrations

import "time"

// Scope says which projects may use an integration. A project scope carries both the project's id (what rows store) and its slug (what
// vault paths and pages use), so a service never looks one up from the other inside a unit of work.
type Scope struct {
	ProjectID int64  // 0 = global: every project may use it
	Project   string // the project's slug; "" when global
}

// Global reports whether every project may use it.
func (s Scope) Global() bool { return s.ProjectID == 0 }

// Check is the outcome of the last check of an integration in words.
type Check struct {
	At   time.Time // zero: never checked
	OK   bool
	Text string
	// Class and Detail are set on a failure (Failed): what went wrong in the owner's terms, and the raw text behind Text (the "Details" disclosure). Both are empty on a success and on a failure saved before they existed (Owner classes it then).
	Class  Class
	Detail string
	// Lacks is HostCheckAnswer.Lacks of a check just run; it is not kept with the row.
	Lacks []string `json:"-"`
}

// UseKind names what uses a credential.
type UseKind string

// The things that can use a credential.
const (
	UseProvider    UseKind = "provider"
	UseToolServer  UseKind = "tool_server"
	UseCodeHost    UseKind = "code_host"
	UseConnector   UseKind = "connector"
	UseEnvFile     UseKind = "env_file"
	UseSkillSource UseKind = "skill_source"
	UseAgent       UseKind = "agent"   // an agent version on a model provider; an agent's current version whose skill list names a skill
	UseProject     UseKind = "project" // a project whose skill list names a skill
	// UseArchivedAgent is an archived agent whose current version holds a model, a provider or a skill: nothing writes an archived agent, and an unarchive must not land on a removed one.
	UseArchivedAgent UseKind = "archived_agent"
)

// Use is one user of a credential, with the page that edits it.
type Use struct {
	Kind    UseKind
	Name    string
	Project string
	Href    string
}

// AuthKind is how a harness signs in to a model provider: the closed vocabulary of providers.auth and of harness manifests.
type AuthKind string

// The sign-in kinds (migrations/0747_baseline.sql, providers.auth).
const (
	AuthAnthropicOAuth AuthKind = "anthropic_oauth"
	AuthAnthropicKey   AuthKind = "anthropic_key"
	AuthBearer         AuthKind = "bearer"
	AuthNone           AuthKind = "none"
)

// AuthKinds is the whole vocabulary, in a stable order.
var AuthKinds = []AuthKind{AuthAnthropicOAuth, AuthAnthropicKey, AuthBearer, AuthNone}
