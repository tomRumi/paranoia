package setup

// The old MCP box of a project's settings (design v3 M3 §7.4): tool servers are added, edited, checked and removed at one place, Resources → Tool servers, and its
// routes answer with a 308 there. The slots a workflow asks for are answered on the project's Environment form (web/screens/environment, design v3 M4 §4).

import (
	"net/http"

	"agent_orchestrator/web/core"
)

// mcpMoved answers the old MCP box's routes: the editor is at Resources → Tool servers now. A 308 keeps the method and the form, so an old form's post lands on the same
// action there; a save from the old form carries none of the page's fields (kind, sign-in), so it is refused there in words and changes nothing.
func (s *S) mcpMoved(to string) editor {
	return func(w http.ResponseWriter, r *http.Request, u *core.User) {
		http.Redirect(w, r, to, http.StatusPermanentRedirect)
	}
}
