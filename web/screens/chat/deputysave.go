package chat

import (
	"context"
	"errors"
	"net/http"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/web/core"
)

// settingsSave turns unattended checks (allow_unattended_oauth) on or off. The owner only; the save and its history row are the service's (pkg/service/settings).
func (c *C) settingsSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner changes this setting.", http.StatusForbidden)
		return
	}
	var ref contract.Refusal
	switch err := c.Settings.SetUnattendedOAuth(r.Context(), contract.ActorID(u.ID), r.FormValue("on") == "1"); {
	case errors.As(err, &ref):
		http.Error(w, ref.Text, ref.Code)
	case err != nil:
		http.Error(w, err.Error(), 500)
	default:
		http.Redirect(w, r, "/settings/deputy?saved=1", http.StatusSeeOther)
	}
}

// delegation is the switches of the page, in the order of config.DeputyClasses; a switch that cannot be read is drawn off.
func (c *C) delegation(ctx context.Context) []ClassVM {
	on, _ := c.Settings.Delegation(ctx)
	var out []ClassVM
	for _, k := range config.DeputyClasses {
		out = append(out, ClassVM{Name: k.Name, Title: k.Title, Words: k.Words, Except: k.Except, On: on[k.Name]})
	}
	return out
}

// delegationSave turns one class of the deputy-owner's actions on or off. The owner only: the deputy-owner's gateway has no action that reaches this; the save and its history row are the
// service's.
func (c *C) delegationSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner changes what the deputy-owner may do.", http.StatusForbidden)
		return
	}
	var ref contract.Refusal
	switch err := c.Settings.SetDeputyMay(r.Context(), contract.ActorID(u.ID), r.FormValue("class"), r.FormValue("on") == "1"); {
	case errors.As(err, &ref):
		http.Error(w, ref.Text, ref.Code)
	case err != nil:
		http.Error(w, err.Error(), 500)
	default:
		http.Redirect(w, r, "/settings/deputy?saved=1", http.StatusSeeOther)
	}
}

// sourceSave names the project whose repository a run with no card reads in /work (setting source_project), or takes it back. The owner only; the checks, the save and its history row are
// the service's.
func (c *C) sourceSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner changes this setting.", http.StatusForbidden)
		return
	}
	var ref contract.Refusal
	switch err := c.Settings.SetSourceProject(r.Context(), contract.ActorID(u.ID), r.FormValue("project")); {
	case errors.As(err, &ref):
		http.Error(w, ref.Text, ref.Code)
	case err != nil:
		http.Error(w, err.Error(), 500)
	default:
		http.Redirect(w, r, "/settings/deputy?saved=1", http.StatusSeeOther)
	}
}
