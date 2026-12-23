package agents

import (
	"regexp"

	"agent_orchestrator/pkg/contract"
)

// nameRe is an agent's name: lower-case words of letters and digits, joined by single dashes, starting with a letter. The name is an actor's name, a workflow node's agent, the
// directory of a run's workspace and a git author, so it stays plain.
var nameRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// DeputyRole is the move role of the deputy-owner: one agent has it, and a new agent never does.
const DeputyRole = "deputy-owner"

// MaxName is the longest agent name.
const MaxName = 40

// CheckName refuses a name an agent cannot have, in words.
func CheckName(name string) error {
	if name == "" {
		return contract.Refuse(422, "The agent needs a name.")
	}
	if len(name) > MaxName || !nameRe.MatchString(name) {
		return contract.Refuse(422, "The agent's name is lower-case letters, digits and single dashes, starting with a letter, at most %d characters (for example doc-writer).", MaxName)
	}
	return nil
}

// What a name is already used by (AgentRepo.NameUse).
const (
	UseAgent    = "agent"
	UseArchived = "archived agent"
	UseActor    = "actor"
)

// Summary is one line of the agents list: the agent, what it is for, and its current version's model and harness.
type Summary struct {
	Name, RoleSummary, MoveRole string
	Provider, Model, Harness    string
	Version                     int
	ModelFamily                 string // "" or the family of a "Latest" choice; Model is then the id a run would take now
	Label                       string // the model as a page shows it (ModelLabel)
	TokenExposed                bool   // the owner accepted that its sign-in token is exposed, and its provider puts one into the container
}
