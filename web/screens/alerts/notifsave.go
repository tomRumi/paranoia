package alerts

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	dom "agent_orchestrator/pkg/domain/settings"
	"agent_orchestrator/web/core"
)

// save takes the owner's topic, the ntfy server address, the CI age limit, the slow-card factor and the phone switches. The rules, the one transaction and the history row (old and new) are the
// service's (pkg/service/settings); the page shows its words.
func (s *S) save(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "only the owner sets notifications", http.StatusForbidden)
		return
	}
	in := dom.Notifications{Topic: strings.TrimSpace(r.FormValue("topic")), URL: strings.TrimSpace(r.FormValue("ntfy_url")),
		CIStaleHours: strings.TrimSpace(r.FormValue("ci_stale_hours")), SlowFactor: strings.TrimSpace(r.FormValue("card_slow_factor"))}
	r.ParseForm()
	for _, name := range r.PostForm["seen"] { // each cause the page showed and the owner left unchecked is muted
		if !slices.Contains(r.PostForm["push"], name) {
			in.Muted = append(in.Muted, name)
		}
	}
	var ref contract.Refusal
	switch err := s.Settings.SaveNotifications(r.Context(), contract.ActorID(u.ID), in); {
	case errors.As(err, &ref):
		s.showSettings(w, r, u, ref.Code, "", ref.Text)
	case err != nil:
		s.showSettings(w, r, u, http.StatusInternalServerError, "", "Not saved: the database refused it.")
	default:
		s.showSettings(w, r, u, http.StatusOK, "Saved. The broker reads it within a minute; use Test to see a notice arrive.", "")
	}
}
