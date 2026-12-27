package chat

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
	dom "agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/web/core"
)

// SchedulesVM is the list of the deputy-owner's scheduled tasks on Settings → Deputy-owner.
type SchedulesVM struct {
	Rows    []SchedVM
	CanEdit bool
	Forms   string // what a schedule may say
	Error   string // the list could not be read
}

// SchedVM is one scheduled task as the page draws it.
type SchedVM struct {
	ID                   int64
	Name, Prompt, Spec   string
	Enabled              bool
	NextUTC, NextOwner   string
	Status, Note, LastAt string // the last run: ok, failed, running, interrupted, waiting (for the model), or "" before the first
	Pill                 string
	Streak               int
	Agent                string
	ChatID, RunID        int64
	Duty                 string // the fixed key of a task the product ships; "memory": the app runs it itself and its text only says what it does
}

func pill(status string) string {
	switch status {
	case dom.OK:
		return "ok"
	case dom.Failed:
		return "warn"
	}
	return "mu"
}

// schedulesVM reads the list through the service the owner's buttons and the deputy-owner's actions share.
func (c *C) schedulesVM(ctx context.Context, canEdit bool) SchedulesVM {
	vm := SchedulesVM{CanEdit: canEdit, Forms: dom.Forms}
	l, err := c.Schedules.List(ctx)
	if err != nil {
		vm.Error = "The scheduled tasks could not be read: " + err.Error()
		return vm
	}
	for _, s := range l {
		r := SchedVM{ID: s.ID, Name: s.Name, Prompt: s.Prompt, Spec: s.Spec, Enabled: s.Enabled, NextUTC: s.NextRunAt.UTC().Format("2006-01-02 15:04 UTC"), NextOwner: dom.OwnerClock(s.NextRunAt),
			Status: s.LastStatus, Note: s.LastNote, Pill: pill(s.LastStatus), Streak: s.FailStreak, Agent: deputy.Agent, ChatID: s.ChatID, RunID: s.LastRunID, Duty: s.Duty}
		if s.LastRunAt != nil {
			r.LastAt = s.LastRunAt.UTC().Format("2006-01-02 15:04 UTC")
		}
		if s.Waiting != "" {
			r.Status, r.Note, r.Pill = "waiting", s.Waiting, "mu"
		}
		vm.Rows = append(vm.Rows, r)
	}
	return vm
}

// schedule runs one change of the owner's list: owner only (the deputy-owner reaches the same service through its own gateway class, behind its own switch), the service's write and
// history row, then back to the list. A refusal is the service's words.
func (c *C) schedule(w http.ResponseWriter, r *http.Request, u *core.User, do func(by contract.ActorID, id int64) error) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner changes the scheduled tasks.", http.StatusForbidden)
		return
	}
	var id int64
	if raw := r.PathValue("id"); raw != "" {
		var err error
		if id, err = strconv.ParseInt(raw, 10, 64); err != nil {
			http.NotFound(w, r)
			return
		}
	}
	var ref contract.Refusal
	switch err := do(contract.ActorID(u.ID), id); {
	case errors.As(err, &ref):
		http.Error(w, ref.Text, ref.Code)
	case err != nil:
		http.Error(w, err.Error(), 500)
	default:
		http.Redirect(w, r, "/settings/deputy?saved=1#schedules", http.StatusSeeOther)
	}
}

func form(r *http.Request) dom.Input {
	return dom.Input{Name: r.FormValue("name"), Prompt: r.FormValue("prompt"), Spec: r.FormValue("spec"), Enabled: r.FormValue("on") == "1"}
}

func (c *C) scheduleCreate(w http.ResponseWriter, r *http.Request, u *core.User) {
	c.schedule(w, r, u, func(by contract.ActorID, _ int64) error {
		_, err := c.Schedules.Create(r.Context(), by, form(r))
		return err
	})
}

func (c *C) scheduleUpdate(w http.ResponseWriter, r *http.Request, u *core.User) {
	c.schedule(w, r, u, func(by contract.ActorID, id int64) error { return c.Schedules.Update(r.Context(), by, id, form(r)) })
}

func (c *C) scheduleSwitch(w http.ResponseWriter, r *http.Request, u *core.User) {
	c.schedule(w, r, u, func(by contract.ActorID, id int64) error {
		return c.Schedules.SetEnabled(r.Context(), by, id, r.FormValue("on") == "1")
	})
}

func (c *C) scheduleRemove(w http.ResponseWriter, r *http.Request, u *core.User) {
	c.schedule(w, r, u, func(by contract.ActorID, id int64) error { return c.Schedules.Remove(r.Context(), by, id) })
}

// schedTplText is the schedules section of the Deputy-owner page: the list with its switch, edit and remove, and the form to add one.
const schedTplText = `
{{define "schedules"}}<div class="mt-4" id="schedules"><div class="d-flex align-items-center gap-2 mb-2"><h2 class="h5 m-0">Scheduled tasks</h2>{{help "Each task is a message the deputy-owner is sent on a schedule, in a session of its own that you can read under Chat. Times are UTC; your clock (CET) is shown next to the next run. The deputy-owner can add and change these itself once you turn on May change: Scheduled tasks."}}</div>
{{if .Error}}<div class="small"><span class="badge spill warn">{{.Error}}</span></div>{{end}}
{{if not .Rows}}<div class="small text-body-secondary mb-2" id="schedule-empty">No scheduled tasks yet.{{if .CanEdit}} Add one below, for example "Security review" every day, or "Updates" every week.{{end}}</div>{{else}}
<div id="schedule-list">
{{range .Rows}}<div class="border rounded p-3 mb-2" data-schedule="{{.ID}}"><div class="d-flex flex-wrap align-items-center gap-2"><span class="fw-semibold">{{.Name}}</span><span class="badge spill {{if .Enabled}}ok{{else}}mu{{end}}" id="schedule-{{.ID}}-state">{{if .Enabled}}On{{else}}Off{{end}}</span>{{if .ChatID}}<a class="xs link" href="/chat/{{.Agent}}/{{.ChatID}}">latest session</a>{{end}}
{{if $.CanEdit}}<span class="ms-auto d-flex gap-2"><form method="post" action="/settings/deputy/schedules/{{.ID}}/switch" class="d-inline"><input type="hidden" name="on" value="{{if .Enabled}}0{{else}}1{{end}}"><button class="btn btn-sm btn-outline-secondary" id="schedule-{{.ID}}-switch">{{if .Enabled}}Turn off{{else}}Turn on{{end}}</button></form>
<form method="post" action="/settings/deputy/schedules/{{.ID}}/remove" class="d-inline"><button class="btn btn-sm btn-outline-danger" id="schedule-{{.ID}}-remove">Remove</button></form></span>{{end}}</div>
<div class="small text-body-secondary mt-1">{{.Prompt}}</div>
<div class="small d-flex flex-wrap column-gap-4 row-gap-1 mt-2"><span><span class="text-body-secondary">Schedule (UTC)</span> {{.Spec}}</span>
<span><span class="text-body-secondary">Next run</span> {{if .Enabled}}{{.NextUTC}} <span class="text-body-secondary">({{.NextOwner}})</span>{{else}}<span class="text-body-secondary">off</span>{{end}}</span>
<span><span class="text-body-secondary">Last run</span> {{if .Status}}<span class="badge spill {{.Pill}}">{{.Status}}</span>{{if gt .Streak 1}} <span class="text-body-secondary">{{.Streak}} in a row</span>{{end}}{{if .LastAt}} <span class="text-body-secondary">{{.LastAt}}</span>{{end}}{{if .RunID}} <a class="xs link" href="/runs/{{.RunID}}">R-{{.RunID}}</a>{{end}}{{else}}<span class="text-body-secondary">not yet</span>{{end}}</span></div>
{{if .Note}}<div class="small text-body-secondary mt-1" id="schedule-{{.ID}}-note">{{.Note}}</div>{{end}}
{{if $.CanEdit}}<details class="mt-2"><summary class="small link">Edit {{.Name}}</summary>{{template "schedule_form" (sformRow . $.Forms)}}</details>{{end}}</div>
{{end}}</div>{{end}}
{{if .CanEdit}}<details id="schedule-add"{{if not .Rows}} open{{end}}><summary class="btn btn-sm btn-outline-secondary">Add a scheduled task</summary>{{template "schedule_form" (sformNew .Forms)}}</details>{{end}}</div>{{end}}

{{define "schedule_form"}}<form method="post" action="/settings/deputy/schedules{{if .ID}}/{{.ID}}{{end}}" class="mt-2" style="max-width:40rem"><div class="mb-2"><label class="form-label small" for="sf-name-{{.ID}}">Name</label><input class="form-control form-control-sm" id="sf-name-{{.ID}}" name="name" value="{{.Name}}" maxlength="80" required></div>
<div class="mb-2"><label class="form-label small" for="sf-spec-{{.ID}}">Schedule (UTC)</label><input class="form-control form-control-sm" id="sf-spec-{{.ID}}" name="spec" value="{{.Spec}}" placeholder="daily at 06:30" required><div class="form-text">{{.Forms}}</div></div>
{{if eq .Duty "memory"}}<input type="hidden" name="prompt" value="{{.Prompt}}">{{else}}<div class="mb-2"><label class="form-label small" for="sf-prompt-{{.ID}}">What the deputy-owner is told</label><textarea class="form-control form-control-sm" id="sf-prompt-{{.ID}}" name="prompt" rows="3" required>{{.Prompt}}</textarea></div>{{end}}
<div class="form-check mb-2"><input class="form-check-input" type="checkbox" name="on" value="1" id="sf-on-{{.ID}}"{{if .Enabled}} checked{{end}}><label class="form-check-label small" for="sf-on-{{.ID}}">On</label></div>
<button class="btn btn-sm btn-primary">{{if .ID}}Save{{else}}Add{{end}}</button></form>{{end}}
`

// SchedForm is what the add and edit form draws: a row (an edit), or nothing (an add, on by default).
type SchedForm struct {
	SchedVM
	Forms string
}

// sformRow is the form of an edit: the row's own values.
func sformRow(r SchedVM, forms string) SchedForm { return SchedForm{r, forms} }

// sformNew is the form of an add: a new schedule, on.
func sformNew(forms string) SchedForm { return SchedForm{SchedVM{Enabled: true}, forms} }
