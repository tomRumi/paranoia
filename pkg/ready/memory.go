package ready

import (
	"fmt"
	"strings"

	"agent_orchestrator/pkg/memory"
)

// MemoryProblem is a run's missing token of a memory server, in words and with the page that repairs it: the same finding for the broker's grant and the readiness check. A chat shows the
// words only, so they name the page. pathTpl is the server's credential path (mcp_servers.cred_path).
func MemoryProblem(server, pathTpl, project, agent string) Problem {
	var text string
	var fix Fix
	switch {
	case strings.Contains(pathTpl, "{project}"):
		text = fmt.Sprintf("%s has no token for the agent %s in project %q. Open the project's page (/projects/%s) and press Make memory tokens, then Re-run.", server, agent, project, project)
		fix = Fix{Href: "/projects/" + project + "#memory-tokens", Label: "Open the project's page"}
	case strings.Contains(pathTpl, "{agent}"):
		text = fmt.Sprintf("%s has no token for the agent %s. Open the agent's page (/agents/%s/config) and press Make memory tokens, then Re-run.", server, agent, agent)
		if _, err := memory.AgentNS(agent); err != nil {
			text = fmt.Sprintf("%s has no token for the agent %s: its name is longer than 35 characters, so it cannot have a notebook. Make a copy under a shorter name (New agent) and put the copy into the workflow, then Re-run.", server, agent)
		}
		fix = Fix{Href: "/agents/" + agent + "/config", Label: "Open the agent's page"}
	default:
		text = fmt.Sprintf("%s has no token. A deployment makes it (Settings → Deploy), then Re-run.", server)
		fix = Fix{Href: "/settings/deploy", Label: "Open Deploy"}
	}
	return Problem{Code: "memory_binding_missing", Class: Configuration, Text: text, Fix: &fix}
}
