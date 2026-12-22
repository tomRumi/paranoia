package integrations

import (
	"context"
	"errors"

	"agent_orchestrator/pkg/domain/environment"
)

// The repository ports. They are declared here, not in the service, because UnitOfWork.Do hands its callback a Repos: the store and the
// in-memory fake must name the same type, and neither may import the service (ADR 0001).

// UnitOfWork runs changes in one transaction.
type UnitOfWork interface {
	// Do runs fn in one transaction: fn's Repos are bound to it, and nothing fn wrote is kept unless fn returns nil. fn gets the ctx to use
	// inside the unit; a Do called with it is refused with ErrNestedUnit (BeginUnit).
	Do(ctx context.Context, fn func(ctx context.Context, r Repos) error) error
	// Read is Repos outside any transaction; its writes fail with ErrReadOnly.
	Read() Repos
}

// Repos are the repositories of one unit of work. Each integration's PR adds its own.
type Repos interface {
	History() HistoryRepo
	Settings() SettingsRepo
	Credentials() CredentialRepo
	Projects() ProjectsRepo
	ToolServers() ToolServerRepo
	Providers() ProviderRepo
	SkillSources() SkillSourceRepo
	CodeHosts() CodeHostRepo
	Environments() EnvironmentRepo
	Targets() TargetRepo
}

// EnvironmentRepo is ao.envs and ao.env_versions as the Environment form reads and saves them, and the project's current workflow and its agents the form shows (read
// only). It records no history: the service does, in the same unit.
type EnvironmentRepo interface {
	// Get is the current version of the environment of that name; a missing one is a 404 refusal, a version whose stored lists cannot be read an error in words.
	Get(ctx context.Context, name string) (environment.Current, error)
	// OfProject is the name of the project's own environment; a project that is missing, archived or has no environment is a 404 refusal.
	OfProject(ctx context.Context, slug string) (string, error)
	// OfSystem is the name of the system project's environment (the project of kind system); none is a 404 refusal.
	OfSystem(ctx context.Context) (string, error)
	// Versions is the newest n versions of the environment, newest first.
	Versions(ctx context.Context, name string, n int) ([]environment.VersionRow, error)
	// Workflow is the agent and gate nodes of the project's current workflow, in graph order, and the current version of each agent they run, by name.
	Workflow(ctx context.Context, project string) ([]environment.WorkflowNode, []environment.AgentRole, error)
	// Save writes the next version of the environment from ch and makes it current. The environment is locked first, so of two saves opened on version base only the
	// first is kept: the other, and any save whose base is not the current version, is a 409 refusal that changes nothing. It returns the version made.
	Save(ctx context.Context, by int64, name string, base int, ch environment.Change) (int, error)
	// PlanInputs is what a run that would start now for the node of the project's workflow reads (store.PlanInputs, the would-be key): environment.Compose takes it. A node the
	// workflow does not have, or whose agent is missing, is an error in words.
	PlanInputs(ctx context.Context, project, node string) (environment.Inputs, error)
	// CardLessPlanInputs is what a run with no card of agent (a chat, a check) reads if it started now in mode in the project's environment (store.PlanInputs, the card-less key); an
	// empty project is the system project. It has no node, so no slot asks for a server. An agent or a project that is not there is an error in words.
	CardLessPlanInputs(ctx context.Context, project, agent, mode string) (environment.Inputs, error)
	// Recorded is the plan the grant recorded on the run (runs.plan). A run that is not there is a 404 refusal; one started before plans were recorded has Plan nil.
	Recorded(ctx context.Context, run int64) (environment.Recorded, error)
	// ImageCheck is what the image of digest was found to hold (ao.image_checks); nil: it was never checked. ImageNeeds is every command the installed harnesses need in an image.
	ImageCheck(ctx context.Context, digest string) (*environment.ImageCheck, error)
	ImageNeeds(ctx context.Context) ([]string, error)
	// ImageBuild is the latest image build of the project (or of the template's runtime stack its image came from) in any state, a failed one with its cause; nil: there is none.
	ImageBuild(ctx context.Context, project string) (*environment.ImageBuild, error)
	// FolderIncomplete is whether the project's memory or vault folder is not made: one of those two creation steps has not run or did not end ok. A project that is not there is a 404 refusal.
	FolderIncomplete(ctx context.Context, project string) (bool, error)
}

// TargetRepo is ao.project_targets (migration 0740): a project's targets, each with the tool server it is reached by. It records no history: the service does, in the same unit.
type TargetRepo interface {
	// List is the project's live targets by name, each with its server as ToolServers().Get has it; a project that is missing is a 404 refusal.
	List(ctx context.Context, project string) ([]Target, error)
	// Get is one live target of the project; a missing one is a 404 refusal.
	Get(ctx context.Context, project, name string) (Target, error)
	// Add inserts a target of the server (an id from ToolServers().Save) and returns it. A name a live target of the project has is a 422 refusal.
	Add(ctx context.Context, project, name string, mayChange bool, server int64) (Target, error)
	// Update sets the target's name and may-change; a name another live target has is a 422 refusal.
	Update(ctx context.Context, id int64, name string, mayChange bool) error
	// Drop is the tombstone of the target (removed_at); its name may be used again. The runs that are going are the caller's to check (LiveRuns).
	Drop(ctx context.Context, id int64) error
	// ProjectLiveRuns is every run that is going in the project (starting or running, with or without a recorded plan), each a UseLiveRun with its page.
	ProjectLiveRuns(ctx context.Context, project string) ([]Use, error)
	// LiveRuns is the runs that are going in the project and were started with the target (their recorded plan names it), each a UseLiveRun with its page.
	LiveRuns(ctx context.Context, project, name string) ([]Use, error)
}

// CredentialFilter narrows a list of credentials. A nil Scope is every scope; an empty Classes is every class but managed, which IncludeManaged adds.
type CredentialFilter struct {
	Scope          *Scope
	Classes        []CredentialClass
	IncludeManaged bool
}

// CredentialRepo is ao.secret_refs: the names of the vault's entries, never a value.
type CredentialRepo interface {
	List(ctx context.Context, f CredentialFilter) ([]Credential, error)
	// Get is one row by its name; a missing one is a 404 refusal.
	Get(ctx context.Context, name string) (Credential, error)
	// ByID is one row by its id; a missing one is a 404 refusal.
	ByID(ctx context.Context, id int64) (Credential, error)
	// Declare adds the rows (one per field), by the actor by; a name that exists is a 422 refusal. It returns the rows with their ids.
	Declare(ctx context.Context, by int64, rows []Credential) ([]Credential, error)
	// RemoveEntry is the tombstone of every row of the vault entry (mount/path); it returns how many. The holders are the caller's to release first.
	RemoveEntry(ctx context.Context, fullPath string) (int, error)
	// UsedBy is who uses each of the rows: providers, tool servers, connectors (by name) the current versions of environments, and the versions live runs started from (design M3 §3.2).
	// It reads the rows' ids and names from refs, not from the table, so a unit that has just deleted them can ask again (Remove's recheck).
	UsedBy(ctx context.Context, refs []Credential) (map[int64][]Use, error)
}

// ToolServerRepo is ao.mcp_servers and the classes of their tools (ao.mcp_tools). It records no history: the service (or pkg/mcpreg for the seed and the CLI) does, in the same unit.
type ToolServerRepo interface {
	// List is every server by name, with its seen tools' classes, its last check and its uses.
	List(ctx context.Context) ([]ToolServer, error)
	// Get is one server by name, as List has it; a missing one is a 404 refusal.
	Get(ctx context.Context, name string) (ToolServer, error)
	// Save writes the server as w says (ToolServerSave) and returns its id. wrote is false when the seed's write met a row a person saved, which it leaves as it is. A credential
	// name that is no credential is a 422 refusal; a save that would change a server's kind (HTTP or stdio) is a 409 refusal.
	Save(ctx context.Context, w ToolServerSave) (id int64, wrote bool, err error)
	// Drop is the tombstone of the server (its tools' classes stay with the row). The holds (UsedBy) are the caller's to release first.
	Drop(ctx context.Context, id int64) error
	// RecordCheck keeps the outcome of the owner's last check of the server.
	RecordCheck(ctx context.Context, name string, c Check) error
	// Choices is the picker of an environment of the project ("" = of no project, the template): see ToolPicker and OfferedTo.
	Choices(ctx context.Context, project string) (ToolPicker, error)
	// Carriers is, for a server started inside the run, each environment's current version and whether its image carries the program (pkg/domain/environment ImageCarries's rule).
	Carriers(ctx context.Context, name string) ([]Carrier, error)
}

// Carrier is one environment and whether its image carries a stdio server's program.
type Carrier struct {
	Env, Project string // Project "" for the template
	Carries      bool
}

// ProviderRepo is ao.providers and ao.provider_models: the model providers agents run on, their models, and the key credential each names (never a value).
type ProviderRepo interface {
	// List is every provider by name, with its key credential (no value), last check and models.
	List(ctx context.Context) ([]Provider, error)
	// Get is one provider by name, as List gives it; a missing one is a 404 refusal.
	Get(ctx context.Context, name string) (Provider, error)
	// Create inserts the provider (name, module, wire, base URL, auth, enabled, note, module config, egress hosts) and returns it with its id; a name that exists is a 422 refusal.
	Create(ctx context.Context, p Provider) (Provider, error)
	// SetKey names the credential row (class provider_key) that holds the provider's key.
	SetKey(ctx context.Context, id, credID int64) error
	// SetEnabled switches the provider on or off.
	SetEnabled(ctx context.Context, id int64, on bool) error
	// RecordCheck keeps the outcome of the provider's last check (providers.last_test_*).
	RecordCheck(ctx context.Context, id int64, c Check) error
	// SetEgress keeps the hosts a run of the provider may reach besides its environment's (providers.egress_hosts, migration 0728).
	SetEgress(ctx context.Context, id int64, hosts []string) error
	// Harnesses is the current harness versions with the sign-in kinds their manifests accept and whether each is proven (what a provider pairs with).
	Harnesses(ctx context.Context) ([]Harness, error)
	// PutModel adds the model, or sets its limits, vision and enabled when the provider has it.
	PutModel(ctx context.Context, id int64, m Model) error
	// RemoveModel is the tombstone of the model (PutModel of the same model brings it back); a missing one is a 404 refusal.
	RemoveModel(ctx context.Context, id int64, model string) error
	// UsedBy is the agents whose current version is on the provider, with a model on that model (older versions are history and hold nothing).
	UsedBy(ctx context.Context, id int64, model string) ([]Use, error)
	// LiveRuns is the runs that are going on the provider, with a model on that model (UseLiveRun, each with its page).
	LiveRuns(ctx context.Context, id int64, model string) ([]Use, error)
	// Remove is the tombstone of the provider and its models: agent versions and runs keep naming the row. The holders are the caller's to release first.
	Remove(ctx context.Context, id int64) error
}

// SkillSourceRepo is ao.skill_sources (migration 0729): the git repositories skills come from, the commit each was last fetched at, and the credential each names (never a
// value). It records no history: the service does, in the same unit.
type SkillSourceRepo interface {
	// List is every source, local first, then by name, each with its credential (no value) and last fetch.
	List(ctx context.Context) ([]SkillSource, error)
	// Get is one source by name; a missing one is a 404 refusal.
	Get(ctx context.Context, name string) (SkillSource, error)
	// Add inserts a git source (name, address, branch, credential id or none) by the actor by and returns it with its id; a name that exists is a 422 refusal, a credential that
	// is no credential a 422 refusal.
	Add(ctx context.Context, by int64, s SkillSource) (SkillSource, error)
	// RecordFetch keeps the outcome of the source's last fetch; head "" leaves the head it had (a failed fetch does not forget the commit runs could use).
	RecordFetch(ctx context.Context, id int64, head string, c Check) error
	// Listers is, for each skill of the source that a list names, who names it: the agents whose current version lists it and the projects that list it (an unqualified name is
	// a skill of local). Keyed by the skill's name within the source.
	Listers(ctx context.Context, source string) (map[string][]Use, error)
	// Remove is the tombstone of the source; the local one is a 409 refusal, a missing one a 404. The holds (Listers) are the caller's to release first.
	Remove(ctx context.Context, id int64) error
	// SetCredential names the credential row that signs in to the source (nil: none).
	SetCredential(ctx context.Context, id int64, credID *int64) error
	// SetAllSkills turns the source's "every run gets all its skills" switch on or off; a missing source is a 404 refusal.
	SetAllSkills(ctx context.Context, id int64, on bool) error
}

// CodeHostRepo is ao.code_hosts and the projects' picks of a host (projects.code_host_id, repo): the registered code hosts, their bot token and webhook secret by name, never a value.
// It records no history: the service does, in the same unit.
type CodeHostRepo interface {
	// List is every host by name, with its token and webhook credentials (no value), its last check and the projects assigned to it.
	List(ctx context.Context) ([]CodeHost, error)
	// Get is one host by name, as List gives it; a missing one is a 404 refusal.
	Get(ctx context.Context, name string) (CodeHost, error)
	// Register inserts the host (name, module, addresses, bundled, host_config) by the actor by and returns it with its id; a name that exists is a 422 refusal.
	Register(ctx context.Context, by int64, h CodeHost) (CodeHost, error)
	// SetToken names the credential row (class tool, connector only) that holds the host's bot token.
	SetToken(ctx context.Context, id, credID int64) error
	// SetWebhookSecret names the managed row of the webhook secret; it is declared (WebhookSecret's name, at <mount>/services/forgejo-webhook#secret) when no row holds that
	// entry yet. It returns the row.
	SetWebhookSecret(ctx context.Context, id int64, mount string) (Credential, error)
	// RecordCheck keeps the outcome of the host's last host_check: the bot's login and the token's scopes (nil: not readable) with it, and hc, the host_config of the module as
	// installed now, so the row never lags its module (pass the stored one when the module cannot be read).
	RecordCheck(ctx context.Context, id int64, c Check, bot string, scopes []string, hc HostConfig) error
	// Remove is the tombstone of the host. The projects assigned to it are the caller's to release first (Unassign).
	Remove(ctx context.Context, id int64) error
	// Project is the project's code-host state: its connector and config as stored, and the host and repository it picked; a missing project is a 404 refusal.
	Project(ctx context.Context, slug string) (ProjectCode, error)
	// AssignToProject makes the project's connector the host's: code_host_id and repo, projects.connector = the host's module, and connector_config as given (the caller keeps
	// the row's keys: KeptForRollback).
	AssignToProject(ctx context.Context, slug string, hostID int64, repo string, cfg map[string]any) error
	// RecordWebhook keeps the outcome of the last try at the project's webhook.
	RecordWebhook(ctx context.Context, slug string, ok bool, text string) error
	// Unassign sets the project back to its connector configured by hand: code_host_id and repo cleared, connector and connector_config left as they are.
	Unassign(ctx context.Context, slug string) error
}

// ProjectsRepo reads the projects a scope can name.
type ProjectsRepo interface {
	// Scopes is every project as a scope, by slug.
	Scopes(ctx context.Context) ([]Scope, error)
	// Scope is one project's scope; a missing one is a 404 refusal.
	Scope(ctx context.Context, slug string) (Scope, error)
}

// HistoryRepo is the one writer of ao.history for the integrations.
type HistoryRepo interface {
	Record(ctx context.Context, e HistoryEntry) error
	// Recent is the newest n rows, newest first.
	Recent(ctx context.Context, n int) ([]HistoryEntry, error)
}

// SettingsRepo reads ao.settings; config.Get gives a typed value.
type SettingsRepo interface {
	Lookup(ctx context.Context, name string) (raw []byte, ok bool, err error)
}

// ErrReadOnly is a write through UnitOfWork.Read.
var ErrReadOnly = errors.New("a write outside a unit of work: use UnitOfWork.Do")

// ErrNestedUnit is a Do inside another Do. One rule for every implementation: a unit of work is never nested, so no change can commit apart
// from the unit around it (Postgres would open a second transaction, the fake would wait for itself).
var ErrNestedUnit = errors.New("a unit of work inside another one: do the work in the outer unit")

type unitKey struct{}

// BeginUnit is the check every UnitOfWork.Do makes first: it refuses a ctx that is already inside a unit, and marks the ctx fn gets.
func BeginUnit(ctx context.Context) (context.Context, error) {
	if ctx.Value(unitKey{}) != nil {
		return ctx, ErrNestedUnit
	}
	return context.WithValue(ctx, unitKey{}, true), nil
}
