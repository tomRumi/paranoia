package setup

import (
	"errors"
	"net/http"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/web/core"
)

// neverHostsSave adds a host to the never list, or removes one (pkg/service/settings holds the rules). The owner only.
func (s *S) neverHostsSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		host, action, by := strings.TrimSpace(r.PostForm.Get("host")), r.PostForm.Get("action"), contract.ActorID(u.ID)
		var err error
		switch action {
		case "add":
			err = s.Settings.AddNeverHost(r.Context(), by, host)
		case "remove":
			err = s.Settings.RemoveNeverHost(r.Context(), by, host)
		default:
			http.Error(w, "bad action", 400)
			return
		}
		var ref contract.Refusal
		switch {
		case errors.As(err, &ref):
			s.showLimits(w, r, u, ref.Code, ref.Text, "")
		case err != nil:
			http.Error(w, err.Error(), 500)
		default:
			http.Redirect(w, r, "/settings/limits#never-list", http.StatusSeeOther) // the list on the page is the confirmation
		}
	})(w, r, u)
}
