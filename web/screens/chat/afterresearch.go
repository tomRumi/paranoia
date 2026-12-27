package chat

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/web/core"
)

// AfterVM is one "allowed after research without confirmation" switch of the Deputy-owner page (slice 10C): a held class, or the tool servers with a login.
type AfterVM struct {
	Name, Title, Words, Note string
	On                       bool
}

// afterResearch is the switches in the order of config.AfterResearchSwitches; one that cannot be read is drawn off (and is off: the hold reads it the same way).
func (c *C) afterResearch(ctx context.Context) []AfterVM {
	on, _ := c.Settings.AfterResearchAll(ctx)
	var out []AfterVM
	for _, s := range config.AfterResearchSwitches {
		out = append(out, AfterVM{Name: s.Name, Title: s.Title, Words: s.Words, Note: s.Note, On: on[s.Name]})
	}
	return out
}

// afterResearchSave turns one switch after research on or off. The owner only: the deputy-owner's gateway has no action that reaches it; the save and its history row are the service's.
func (c *C) afterResearchSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner changes what the deputy-owner may do after research.", http.StatusForbidden)
		return
	}
	var ref contract.Refusal
	switch err := c.Settings.SetAfterResearch(r.Context(), contract.ActorID(u.ID), r.FormValue("name"), r.FormValue("on") == "1"); {
	case errors.As(err, &ref):
		http.Error(w, ref.Text, ref.Code)
	case err != nil:
		http.Error(w, err.Error(), 500)
	default:
		http.Redirect(w, r, "/settings/deputy?saved=1#after-research", http.StatusSeeOther)
	}
}

// afterTplText is the section; its lines join with no separator, so a line break never lands in the markup.
var afterTplText = strings.Join([]string{
	`{{define "after_research"}}<div class="mt-4" id="after-research"><h2 class="h6 mb-1">Allowed after research without confirmation</h2>`,
	`<p class="small text-body-secondary mb-2">Once the deputy-owner has received a research answer in a chat session, every later turn of that session is research-marked, until New session. `,
	`In a marked turn the actions below wait for your Do it in the thread, unless you allow them here; a card move always waits. Its comments, proposals, checks, alert acks and Backlog triage stay free. `,
	`A switch here never widens the delegation above: an action of a class that is off stays refused.</p>`,
	`<p class="small text-body-secondary mb-2" id="after-notes">Memory notes are not among them and never wait for you. A note written in a turn that read the open web or research, or whose writes are held, is set aside, `,
	`screened by clef, and kept or dropped by a separate run of the deputy-owner, so that nothing an outsider wrote reaches memory unchecked. A note clef marks suspect is dropped, and so is one whose text it cannot score. While the screen cannot be asked, for example with clef as the scorer and no provider chosen above, notes wait and are not lost. The session's thread says what became of each. Recall does not wait.</p>`,
	`<div class="table-responsive"><table class="table align-middle stk" id="after-switches"><thead><tr><th scope="col">After research</th><th scope="col">What waits for Do it</th>`,
	`<th scope="col">State</th><th scope="col"><span class="visually-hidden">Action</span></th></tr></thead><tbody>`,
	`{{range .AfterResearch}}<tr data-after="{{.Name}}"><td class="fw-semibold">{{.Title}}</td><td class="small text-body-secondary">`,
	`{{if .On}}On: done without your confirmation in a research-marked turn.{{else}}Off: waits for your Do it in a research-marked turn.{{end}} It covers: {{.Words}}.{{with .Note}} {{.}}.{{end}}</td>`,
	`<td><span class="badge spill {{if .On}}warn{{else}}mu{{end}}" id="after-{{.Name}}-state">{{if .On}}On{{else}}Off{{end}}</span></td>`,
	`<td class="text-end">{{if $.CanEdit}}<form method="post" action="/settings/deputy/after-research"><input type="hidden" name="name" value="{{.Name}}">`,
	`<input type="hidden" name="on" value="{{if .On}}0{{else}}1{{end}}"><button class="btn btn-sm btn-outline-secondary" id="after-{{.Name}}">{{if .On}}Turn off{{else}}Turn on{{end}}</button></form>{{end}}</td></tr>{{end}}`,
	`</tbody></table></div></div>{{end}}`,
}, "")
