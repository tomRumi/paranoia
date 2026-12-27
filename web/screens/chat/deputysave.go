package chat

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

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

// alertHoursSave sets the hours between looks at one problem. The owner only; a value outside the range is refused in words on the page.
func (c *C) alertHoursSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner changes this setting.", http.StatusForbidden)
		return
	}
	hours, err := strconv.Atoi(strings.TrimSpace(r.FormValue("hours")))
	if err != nil {
		hours = 0 // not a number: refused with the range
	}
	var ref contract.Refusal
	switch err := c.Settings.SetAlertLookHours(r.Context(), contract.ActorID(u.ID), hours); {
	case errors.As(err, &ref):
		c.showSettings(w, r, u, ref.Code, ref.Text)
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
