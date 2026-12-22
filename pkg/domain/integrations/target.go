package integrations

import (
	"regexp"
	"strings"

	"agent_orchestrator/pkg/contract"
)

// UseTarget is a project's target that is reached through a tool server (ao.project_targets): a use of the server that Remove releases by removing the target.
const UseTarget UseKind = "target"

// ObjTarget is a project's target, what its own Remove acts on. It is named "<project>/<target>".
const ObjTarget ObjectKind = "target"

// Target is one thing outside Paranoia that a project's agents work on, as the project's Targets tab shows it (a row of ao.project_targets with its tool server).
type Target struct {
	ID        int64
	Project   string
	Name      string
	MayChange bool       // agents may change it; false: they only read it, whatever a step's mode
	Server    ToolServer // the MCP server it is reached by, as the Tool servers list has it (tools classed, last check, sign-in)
}

var targetNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// CheckTargetName is the one rule for a target's name: it is in a URL of the Remove dialog and on the plan, so lower case letters, digits, hyphens and underscores.
func CheckTargetName(name string) error {
	if !targetNameRe.MatchString(name) {
		return contract.Refuse(422, "The target name %q must be lower case letters, digits, hyphens and underscores, starting with a letter or digit, at most 40 characters.", name)
	}
	return nil
}

// TargetKey is the name a Remove names a target by: "<project>/<target>".
func TargetKey(project, target string) string { return project + "/" + target }

// SplitTargetKey is TargetKey read back.
func SplitTargetKey(key string) (project, target string, ok bool) {
	project, target, ok = strings.Cut(key, "/")
	return project, target, ok && project != "" && target != ""
}

// ToolCounts splits the tools the server was seen to offer by class: read tools, and write tools (write and dangerous: both change something).
func (s ToolServer) ToolCounts() (read, write int) {
	for _, c := range s.Classes {
		if c == "read" {
			read++
		} else {
			write++
		}
	}
	return read, write
}

// TargetSave is what a person types for a target: its name, whether agents may change it, and the tool server it is reached by. New says the
// server is made with the target (project-scoped, from Server); otherwise the target keeps the server it has and Server edits it.
type TargetSave struct {
	Name      string
	MayChange bool
	Server    ToolServer
}
