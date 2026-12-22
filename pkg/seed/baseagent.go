package seed

import "agent_orchestrator/pkg/contract"

// baseAgent is one agent of seed/base.json: its name and role, its own permission rows laid on the base matrix, and the reach its first version has.
type baseAgent struct {
	Name        string         `json:"name"`
	MoveRole    string         `json:"move_role"`
	RoleSummary string         `json:"role_summary"`
	Permissions contract.Perms `json:"permissions"`
	// OpenWeb and NoToolServers are the agent's reach (migration 0746) as its first version has it; the token exposure is never seeded: it is the owner's to accept.
	OpenWeb       bool `json:"open_web"`
	NoToolServers bool `json:"no_tool_servers"`
	Browser       bool `json:"browser"` // its runs start under the browser's seccomp profile
}
