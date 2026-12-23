package agents

import (
	"context"

	"agent_orchestrator/pkg/domain/integrations"
)

// UnitOfWork is the integrations one for this domain's repositories: Do runs fn in one transaction (never nested: integrations.BeginUnit), Read is the repositories outside any
// transaction, whose writes fail with integrations.ErrReadOnly.
type UnitOfWork interface {
	Do(ctx context.Context, fn func(ctx context.Context, r Repos) error) error
	Read() Repos
}

// Repos are the repositories of one unit of work.
type Repos interface {
	History() integrations.HistoryRepo
	Agents() AgentRepo
	Instructions() InstructionRepo
}

// AgentRepo is ao.agents and ao.agent_versions with the provider and harness rows a Config is held against. It records no history: the service does, in the same unit.
type AgentRepo interface {
	// Current is the current version of the agent of that name, locked for the unit's writes; a missing or archived agent is a 404 refusal.
	Current(ctx context.Context, name string) (Version, error)
	// NameUse says what the name is already used by: UseAgent, UseArchived (an archived agent keeps its name), UseActor (a user or system actor has it), or "" when it is free.
	NameUse(ctx context.Context, name string) (string, error)
	// Create makes the agent row (and its actor) with no version yet and returns its id; the service saves version 1 in the same unit.
	Create(ctx context.Context, name, roleSummary, moveRole string) (int64, error)
	// List is the agents that are not archived, by name, with their current version's model and harness.
	List(ctx context.Context) ([]Summary, error)
	// MoveRoleOf is the move role of the agent of that name.
	MoveRoleOf(ctx context.Context, name string) (string, error)
	// MoveRoles are the move roles the agents carry, sorted: the roles a workflow's steps are given to.
	MoveRoles(ctx context.Context) ([]string, error)
	// Save writes v as the agent's next version (v.Version, created by `by`) and makes it current. The version a running run holds is never touched.
	Save(ctx context.Context, v Version, by int64) error
	Versions(ctx context.Context, name string, n int) ([]VersionRow, error)
	// ProviderByName and ProviderByID: ok is false when there is no such provider.
	ProviderByName(ctx context.Context, name string) (Provider, bool, error)
	ProviderByID(ctx context.Context, id int64) (Provider, bool, error)
	// EnabledProviders are the enabled providers by name.
	EnabledProviders(ctx context.Context) ([]Provider, error)
	// ChatEnv is the name of the environment every chat session runs in (pkg/chat Runner.Env), empty when there is none.
	ChatEnv(ctx context.Context) (string, error)
	// EnabledModels is the one list of models a provider gives an agent, sorted.
	EnabledModels(ctx context.Context, provider string) ([]string, error)
	// ModelOwners names, comma separated, the providers that list the model; "" = none.
	ModelOwners(ctx context.Context, model string) (string, error)
	// Harness is the current version of the installed harness of that name; nil when it is not installed.
	Harness(ctx context.Context, name string) (*Harness, error)
	// ProvenHarnesses are the current harnesses that passed their contract test, by name, with Works set against the provider's sign-in kind (an unknown provider: none works).
	ProvenHarnesses(ctx context.Context, provider string) ([]HarnessOpt, error)
}

// InstructionRepo is ao.instruction_versions: the common rules (project nil) and the project instructions. It records no history: the service does.
type InstructionRepo interface {
	// Lock serialises writers of the next version number until the unit ends.
	Lock(ctx context.Context) error
	// Latest is the newest version's text and number; "" and 0 when there is none.
	Latest(ctx context.Context, project *int64) (text string, version int, err error)
	Add(ctx context.Context, project *int64, version int, text, note string, by int64) error
	Versions(ctx context.Context, project *int64, n int) ([]VersionRow, error)
	// Project is the id of an unarchived project of that slug; otherwise a 404 refusal.
	Project(ctx context.Context, slug string) (int64, error)
}
