package chat

// A session about a project (PAR-110): the project it was made about, what the agent asked to reach, and the owner's Allow, Refuse, Take back and one click after research.
// A login typed into a request goes to pkg/chat and is never drawn back.

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/web/core"
)

// AboutVM is the project of a session and its access; the zero value draws nothing.
type AboutVM struct {
	Project          string
	ProjectArchived  bool
	Allowed, Waiting []chat.AccessRequest
	Confirm          string // what to go on using after research; "": nothing to ask
}

func (c *C) aboutVM(ctx context.Context, chatID int64) (v AboutVM, err error) {
	if v.Project, v.ProjectArchived, err = c.Chats.ProjectOf(ctx, chatID); err != nil || v.Project == "" {
		return v, err
	}
	list, err := c.Chats.Requests(ctx, chatID)
	return About(v.Project, v.ProjectArchived, list), err
}

// About sorts the session's requests into what the thread draws (tests draw it without a database).
func About(project string, archived bool, list []chat.AccessRequest) AboutVM {
	v := AboutVM{Project: project, ProjectArchived: archived}
	var behind []string
	for _, a := range list {
		switch a.State {
		case "requested":
			v.Waiting = append(v.Waiting, a)
		case "allowed":
			v.Allowed = append(v.Allowed, a)
			if a.Confirm {
				behind = append(behind, a.What())
			}
		}
	}
	if n := len(behind); n > 1 {
		v.Confirm = strings.Join(behind[:n-1], ", ") + " and " + behind[n-1]
	} else if n == 1 {
		v.Confirm = behind[0]
	}
	return v
}

// maxLoginForm bounds a request's form: a private key is a few kilobytes.
const maxLoginForm = 64 << 10

// typedLogin is the login typed into a request, nil when every field is empty.
func typedLogin(r *http.Request) *chat.Login {
	l := chat.Login{Token: r.PostFormValue("token"), User: r.PostFormValue("user"), Password: r.PostFormValue("password"), Key: r.PostFormValue("ssh_key"), Keep: r.PostFormValue("keep") == "1"}
	switch {
	case strings.TrimSpace(l.Key) != "":
		l.Kind = integrations.SignInSSHKey
	case strings.TrimSpace(l.Token) != "":
		l.Kind = integrations.SignInToken
	case l.User != "" || l.Password != "":
		l.Kind = integrations.SignInBasic
	default:
		return nil
	}
	return &l
}

func (c *C) accessAllow(w http.ResponseWriter, r *http.Request, u *core.User) {
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginForm)
	c.access(w, r, u, func(ctx context.Context, id, chatID int64) error {
		if err := r.ParseForm(); err != nil {
			return err
		}
		return c.Chats.Allow(ctx, chatID, id, u.ID, typedLogin(r))
	})
}

func (c *C) accessRefuse(w http.ResponseWriter, r *http.Request, u *core.User) {
	c.access(w, r, u, func(ctx context.Context, id, chatID int64) error { return c.Chats.Refuse(ctx, chatID, id, u.ID) })
}

func (c *C) accessTakeBack(w http.ResponseWriter, r *http.Request, u *core.User) {
	c.access(w, r, u, func(ctx context.Context, id, chatID int64) error { return c.Chats.TakeBack(ctx, chatID, id, u.ID) })
}

// accessConfirm names no request: it is the one click for all of them.
func (c *C) accessConfirm(w http.ResponseWriter, r *http.Request, u *core.User) {
	c.access(w, r, u, func(ctx context.Context, _, chatID int64) error { return c.Chats.Confirm(ctx, chatID, u.ID) })
}

// access runs one decision of the owner and answers with the thread's messages, as a proposal's decision does.
func (c *C) access(w http.ResponseWriter, r *http.Request, u *core.User, do func(ctx context.Context, id, chatID int64) error) {
	agent, chatID, ok := c.one(w, r, u)
	if !ok {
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
	derr := do(r.Context(), id, chatID)
	vm, err := c.threadVM(r.Context(), u, agent, chatID, false, prefix(r))
	if err != nil {
		vm.Error = err.Error()
	}
	if derr != nil && vm.Error == "" {
		vm.Error = derr.Error()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(c.render("msgs", vm)))
}

// The waiting request's form is hx-preserve: the thread is redrawn every two seconds while an answer is under way, and what is being typed must stay.
const accessTplText = `
{{define "about_pick"}}{{if .Projects}}<div class="chat-about-pick"><label class="xs mu" for="{{.X}}chat-about">Session about</label> <select class="form-select form-select-sm" name="about" id="{{.X}}chat-about"><option value="">none</option>{{range .Projects}}<option value="{{.ID}}"{{if eq (printf "%d" .ID) $.Picked}} selected{{end}}>project {{.Slug}}</option>{{end}}</select></div>{{end}}{{end}}

{{define "about_top"}}{{with .About}}{{if .Project}}<div class="chat-about" id="{{$.X}}about"><div class="sm">About project <a class="link" href="/projects/{{.Project}}">{{.Project}}</a>{{if .ProjectArchived}} · <b>archived: this session can be read, not written in</b>{{end}}</div>{{if .Allowed}}<ul class="chat-allowed" aria-label="Allowed for this session">{{range .Allowed}}<li data-access="{{.ID}}"><span class="sm">Allowed: <b>{{.What}}</b>{{if .ReadOnly}} · read only{{end}}{{if .SessionOnly}} · login for this session only{{end}}{{if .Confirm}} · waiting for your click after research{{end}}</span><form class="chat-inline" hx-post="/chat/{{$.Agent}}/{{$.ChatID}}/access/{{.ID}}/take-back" hx-target="#{{$.X}}msgs" hx-swap="innerHTML" hx-confirm="Take back {{.What}}? The next call is refused. A command already sent to the other machine cannot be recalled."><button class="btn btn-sm btn-outline-secondary" id="{{$.X}}take-back-{{.ID}}" aria-label="Take back {{.What}}">Take back</button></form></li>{{end}}</ul>{{end}}</div>{{end}}{{end}}{{end}}

{{define "about_asks"}}{{range .About.Waiting}}<div class="sm chat-proposal" id="{{$.X}}access-card-{{.ID}}" data-request="{{.ID}}"><div class="xs mu">{{$.Agent}} asks to reach, in project {{$.About.Project}}{{if .RunID}} · <a class="link" href="/runs/{{.RunID}}">run R-{{.RunID}}</a>{{end}}</div><div class="fw-semibold">{{.What}}</div><div class="chat-why">Why: {{.Reason}}</div><div class="xs mu">{{if .ReadOnly}}Read only: the target is read only for agents, so only tools that read are covered.{{else}}Allow covers all of its tools, including ones that change or delete things.{{end}} It lasts until this session ends or you take it back.</div>{{if .Fingerprint}}<div class="xs">Host key fingerprint: <code>{{.Fingerprint}}</code>. Allow accepts this key.</div>{{end}}<form class="chat-login" id="{{$.X}}access-{{.ID}}" hx-preserve="true" hx-post="/chat/{{$.Agent}}/{{$.ChatID}}/access/{{.ID}}/allow" hx-target="#{{$.X}}msgs" hx-swap="innerHTML" hx-disabled-elt="#{{$.X}}allow-{{.ID}}" autocomplete="off">{{if .MayLogin}}<fieldset><legend class="xs mu">{{if .NeedsLogin}}This server has no login. Type one.{{else}}This server has no login stored. Type one if it needs one.{{end}} It goes to the vault, never into the chat.</legend>{{if .SSH}}<label class="xs" for="{{$.X}}key-{{.ID}}">Private key, without a passphrase</label><textarea class="form-control form-control-sm font-monospace" name="ssh_key" id="{{$.X}}key-{{.ID}}" rows="3" spellcheck="false" autocomplete="off" required></textarea>{{else}}<label class="xs" for="{{$.X}}token-{{.ID}}">Token</label><input class="form-control form-control-sm" type="password" name="token" id="{{$.X}}token-{{.ID}}" autocomplete="off"><div class="xs mu">or a user and password</div><label class="xs" for="{{$.X}}user-{{.ID}}">User</label><input class="form-control form-control-sm" name="user" id="{{$.X}}user-{{.ID}}" autocomplete="off" spellcheck="false"><label class="xs" for="{{$.X}}password-{{.ID}}">Password</label><input class="form-control form-control-sm" type="password" name="password" id="{{$.X}}password-{{.ID}}" autocomplete="new-password"><div class="xs mu">A server that signs in with OAuth: use Connect on <a class="link" href="/integrations/tools/{{.Server}}">its page</a>, then Allow here.</div>{{end}}<label class="xs chat-keep"><input type="radio" name="keep" value="" checked> Only for this session: destroyed when it ends</label><label class="xs chat-keep"><input type="radio" name="keep" value="1"> Keep for the project's agents (a shared server gets the project's own copy)</label></fieldset>{{end}}</form><div class="chat-decide"><button type="submit" form="{{$.X}}access-{{.ID}}" class="btn btn-sm btn-primary" id="{{$.X}}allow-{{.ID}}">Allow for this session</button><form hx-post="/chat/{{$.Agent}}/{{$.ChatID}}/access/{{.ID}}/refuse" hx-target="#{{$.X}}msgs" hx-swap="innerHTML"><button class="btn btn-sm btn-outline-secondary" id="{{$.X}}refuse-{{.ID}}">Refuse</button></form></div></div>{{end}}{{with .About.Confirm}}<div class="sm chat-proposal" id="{{$.X}}access-confirm"><div>Research reached this session. Go on using {{.}}?</div><form class="chat-inline" hx-post="/chat/{{$.Agent}}/{{$.ChatID}}/access-confirm" hx-target="#{{$.X}}msgs" hx-swap="innerHTML"><button class="btn btn-sm btn-primary" id="{{$.X}}access-go-on">Go on</button></form></div>{{end}}{{end}}
`
