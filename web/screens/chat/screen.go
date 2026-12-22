package chat

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"agent_orchestrator/pkg/contract"
	stsvc "agent_orchestrator/pkg/service/settings"
	"agent_orchestrator/web/core"
)

// ScreenVM is the Screen section of the Deputy-owner page: how research answers are scored before the deputy-owner reads them (the scorer, its threshold and its provider).
type ScreenVM struct {
	Page       stsvc.ScreenPage
	Backends   []string
	Unreadable bool // the settings could not be read: the section says so and shows the defaults
}

// StateClass and StateText are the pill by the heading: green only when answers are scored (clef with a provider); none, or clef with no provider, score nothing and warn.
func (v ScreenVM) StateClass() string {
	if v.Page.Backend == "none" || v.Page.Provider == "" || v.Unreadable {
		return "warn"
	}
	return "ok"
}

func (v ScreenVM) StateText() string {
	if v.Page.Backend != "none" && v.Page.Provider == "" {
		return v.Page.Backend + ", no provider: nothing is scored"
	}
	return v.Page.Backend
}

// screenVM reads the screen settings through the service.
func (c *C) screenVM(ctx context.Context) ScreenVM {
	p, err := c.Settings.Screen(ctx)
	return ScreenVM{Page: p, Backends: stsvc.ScreenBackends, Unreadable: err != nil}
}

// screenSave saves the scorer, the threshold and the provider. The owner only; the checks, the save and its history row are the service's.
func (c *C) screenSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner changes this setting.", http.StatusForbidden)
		return
	}
	var ref contract.Refusal
	switch err := c.Settings.SaveScreen(r.Context(), contract.ActorID(u.ID), r.FormValue("backend"), r.FormValue("threshold"), r.FormValue("provider")); {
	case errors.As(err, &ref):
		http.Error(w, ref.Text, ref.Code)
	case err != nil:
		http.Error(w, err.Error(), 500)
	default:
		http.Redirect(w, r, "/settings/deputy?saved=1#screen-row", http.StatusSeeOther)
	}
}

// screenTplText is the Screen section; its lines join with no separator, so a line break never lands in the markup.
var screenTplText = strings.Join([]string{
	`{{define "screen"}}<div class="mt-4" id="screen-row"><h2 class="h6 mb-1">Screen for research answers `,
	`<span class="badge spill {{.Screen.StateClass}}" id="screen-state">{{.Screen.StateText}}</span></h2>`,
	`<p class="small text-body-secondary mb-2">Every research answer is scored before the deputy-owner reads it: a score from 0 to 1 for how likely it holds instructions aimed at `,
	`an AI agent. From the threshold up it is shown flagged, with its score, and the deputy-owner is told it is suspect. Nothing is dropped. An answer that could not be scored is `,
	`shown as unscreened, the same as flagged, and so is every answer while no provider is chosen. With the scorer set to none, nothing is screened: answers are shown with no mark, `,
	`and the deputy-owner is not warned.`,
	`{{if .Screen.Unreadable}} The settings could not be read just now; the values below are the defaults.{{end}}</p>`,
	`{{if .CanEdit}}<form method="post" action="/settings/deputy/screen" class="d-flex flex-wrap gap-2 align-items-end">`,
	`<div><label class="form-label small mb-0" for="screen-backend">Scorer</label><select class="form-select form-select-sm w-auto" id="screen-backend" name="backend">`,
	`{{range .Screen.Backends}}<option value="{{.}}"{{if eq . $.Screen.Page.Backend}} selected{{end}}>{{.}}</option>{{end}}</select></div>`,
	`<div><label class="form-label small mb-0" for="screen-threshold">Flag from score</label>`,
	`<input class="form-control form-control-sm screen-th" id="screen-threshold" name="threshold" value="{{.Screen.Page.Threshold}}" inputmode="decimal"></div>`,
	`<div><label class="form-label small mb-0" for="screen-provider">Provider</label><select class="form-select form-select-sm w-auto" id="screen-provider" name="provider">`,
	`<option value=""{{if not .Screen.Page.Provider}} selected{{end}}>none chosen</option>`,
	`{{range .Screen.Page.Providers}}<option value="{{.}}"{{if eq . $.Screen.Page.Provider}} selected{{end}}>{{.}}</option>{{end}}</select></div>`,
	`<button class="btn btn-sm btn-outline-secondary" id="screen-save">Save</button></form>`,
	`{{else}}<div class="small">Scorer {{.Screen.Page.Backend}}, flag from {{.Screen.Page.Threshold}}, `,
	`provider {{if .Screen.Page.Provider}}{{.Screen.Page.Provider}}{{else}}none chosen{{end}}.</div>{{end}}</div>{{end}}`,
}, "")
