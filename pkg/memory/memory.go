// Package memory is the product's side of harness-memory (hms, design 9.2): the names of the namespaces, the tokens of each, the client the broker and the seed command use, and the seed itself.
// hms is the one memory service of the box (ops/units/ao-hms.service). Native behaviour used, from its source (harness-memory):
//   - a token is known by its sha256 and grants one project rights (write, verify, learn_status, name), from the token directory `<dir>/<project>.json`, re-read on every call
//     (internal/access/access.go Load, parse); a file that is group- or other-writable, or malformed, refuses every call that carries a token (access.go checkMode);
//   - every tool resolves its project through the token, so a token of one project can do nothing in another: an empty `project` is the token's only project, a named one must be granted
//     (internal/server/server.go:420 scope, internal/access/access.go:156 Resolve). The gateway therefore sends the agent's arguments as they are;
//   - `learn` with a staged token (learn_status "unverified") lands the note unverified with the grant's name as its author; recall marks each such hit `unverified, by <name>`;
//     a staged token can neither supersede nor retire a note that is not unverified (internal/store/write.go supersede, RetireAs);
//   - `list_memory` lists a project's notes, `verify` (verify right) removes the unverified mark.
//
// One hms project per namespace: the namespace IS the project. What this package adds is only what hms does not do: it mints the tokens, keeps their values in the vault, writes the
// token files, and chooses the namespaces.
package memory

import (
	"fmt"
	"regexp"
)

// Shared is the one namespace every run may read and only the owner writes.
const Shared = "ao-shared"

var nsRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// ValidNamespace: lower case, digits and single hyphens, at most 40, and every namespace of this product starts with `ao-`, so a token file this product writes can never replace a project
// another harness keeps in the same hms (hms's own rule, internal/wiki/project.go, is wider: it also takes dots and underscores).
func ValidNamespace(ns string) bool {
	return len(ns) <= 40 && nsRe.MatchString(ns) && len(ns) > 3 && ns[:3] == "ao-"
}

// ProjectNS and AgentNS name the namespace of a project and of an agent. An error says what is wrong with the name, in words.
func ProjectNS(slug string) (string, error) { return named("ao-p-", slug, "project") }
func AgentNS(agent string) (string, error)  { return named("ao-a-", agent, "agent") }

func named(prefix, name, what string) (string, error) {
	ns := prefix + name
	if !ValidNamespace(ns) {
		return "", fmt.Errorf("the %s name %q cannot make a memory namespace (lower case letters, digits and single hyphens; %q plus the name at most 40 characters)", what, name, prefix)
	}
	return ns, nil
}

// Kind is a field of a namespace's vault entry that is the same in every namespace of its scope. A project's run tokens are per agent: RunField.
type Kind string

const (
	// Agent is what a run's gateway presents for the agent's own notebook: writes land at once, no verify right (design 9.2: "direct, its own notebook"; decision D7).
	Agent Kind = "agent"
	// Read presents no write right: the shared namespace for runs.
	Read Kind = "read"
	// Admin writes and verifies: the review page, the seed command, the owner. Its name is Owner.
	Admin Kind = "admin"
)

// Rights are the entries of a token file (format v1). Name is the grant's name: hms writes it as the author of every note the token learns.
type Rights struct {
	Write       bool   `json:"write"`
	Verify      bool   `json:"verify"`
	LearnStatus string `json:"learn_status,omitempty"`
	Name        string `json:"name,omitempty"`
}

// Owner is the name of every namespace's admin token: the author of what the review page and the seed write.
const Owner = "owner"

// RunField is the vault field of an agent's own staged token for a project namespace (decision D2: one per agent per project, named after the agent).
func RunField(agent string) string { return "run." + agent }

// Token is one token of a namespace: its field in the vault entry (memory/<ns>) and its rights in hms.
type Token struct {
	Field  string
	Rights Rights
}

// TokensOf is the whole permission model of this package: the tokens a namespace of a scope holds. agents names, for a project, every agent that works in it (each gets its own staged
// token, so the author of a note is the agent that wrote it); for an agent namespace, the agent itself; for the shared namespace nothing.
func TokensOf(scope string, agents ...string) []Token {
	admin := Token{string(Admin), Rights{Write: true, Verify: true, Name: Owner}}
	switch scope {
	case "project":
		ts := []Token{admin}
		for _, a := range agents {
			ts = append(ts, Token{RunField(a), Rights{Write: true, LearnStatus: "unverified", Name: a}})
		}
		return ts
	case "agent":
		name := ""
		if len(agents) > 0 {
			name = agents[0]
		}
		return []Token{admin, {string(Agent), Rights{Write: true, Name: name}}}
	}
	return []Token{admin, {string(Read), Rights{}}} // shared
}

// SecretPath is where a namespace's tokens live in the vault: one entry, one field per token. mount/path form, for secret_refs.bao_path.
func SecretPath(mount, ns string) string { return mount + "/memory/" + ns }
