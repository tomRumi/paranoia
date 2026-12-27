package chat

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/web/core"
)

// SessionVM is one session of the open agent.
type SessionVM struct {
	ID          int64
	Label, Date string
	Title       string // the name its user gave it
	On          bool
	Schedule    bool // a schedule owns it: it has no actions
	Look        bool // the deputy-owner opened it for alerts: it is read, and has no actions
	Archived    bool
	Why         string // when and why it ended
	Deletes     string // when it is deleted
	Ending      string // what its end has not done yet
	Project     string // the project the session is about
}

// ListVM is the open agent's sessions, those that ended apart.
type ListVM struct {
	Agent          string
	Current        int64 // the session the page shows; 0: a new one
	Live, Archived []SessionVM
	OOB, Unfolded  bool
	Focus          int64 // the row whose menu takes the focus back
}

// DeleteVM is the question asked before a session is deleted.
type DeleteVM struct {
	Agent, Label          string
	ID, Current           int64
	Daily, Weekly, Deploy int64
}

// deployCopies is how many copies made at a deploy the backup scripts keep.
const deployCopies = 10

func (c *C) registerSessions(m *http.ServeMux, a func(bool, func(http.ResponseWriter, *http.Request, *core.User)) http.HandlerFunc) {
	m.HandleFunc("GET /chat/{agent}/new", a(true, c.blank))
	m.HandleFunc("POST /chat/{agent}/new", a(false, c.start))
	m.HandleFunc("GET /chat/{agent}/sessions", a(false, c.list))
	m.HandleFunc("GET /chat/{agent}/{chat}/rename", a(false, c.renameForm))
	m.HandleFunc("POST /chat/{agent}/{chat}/rename", a(false, c.rename))
	m.HandleFunc("GET /chat/{agent}/{chat}/delete", a(false, c.deleteQuestion))
	m.HandleFunc("POST /chat/{agent}/{chat}/delete", a(false, c.delete))
	m.HandleFunc("POST /chat/{agent}/{chat}/stop", a(false, c.stop))
	m.HandleFunc("POST /chat/{agent}/{chat}/end", a(false, c.end))
}

func day(at string, s chat.Session) SessionVM {
	v := SessionVM{ID: s.ID, Label: s.Label, Title: s.Title, Date: s.At.UTC().Format("2006-01-02"), Schedule: s.Schedule, Look: s.Look, Archived: s.EndedAt != nil, Ending: strings.Join(s.Ending, ", "), Project: s.Project}
	if s.EndedAt == nil {
		return v
	}
	v.Why = "Ended " + s.EndedAt.UTC().Format(at)
	switch s.EndedWhy {
	case "button":
		v.Why += " by " + s.EndedBy
	case "project":
		v.Why += ", because its project was archived"
	default:
		v.Why += ", because it was idle"
	}
	if s.DeleteAt != nil {
		v.Deletes = "Deleted " + s.DeleteAt.UTC().Format("2006-01-02")
	}
	return v
}

// sessions are the open agent's sessions for the user, current marked.
func (c *C) sessions(ctx context.Context, u *core.User, agent string, current int64) (ListVM, error) {
	l := ListVM{Agent: agent, Current: current}
	ss, err := c.Chats.Sessions(ctx, agent, u.ID, u.MoveRole())
	idle := c.Chats.Limit(ctx, chat.IdleEndSetting, chat.DefaultIdleEnd)
	for _, s := range ss {
		v := day("2006-01-02 15:04 UTC", s)
		if s.EndedAt != nil && s.EndedWhy == "idle" && idle > 0 {
			v.Why = strings.Replace(v.Why, "it was idle", "it was idle "+strconv.FormatInt(idle, 10)+" hours", 1)
		}
		v.On = s.ID == current
		if v.Archived {
			l.Archived = append(l.Archived, v)
			l.Unfolded = l.Unfolded || v.On
		} else {
			l.Live = append(l.Live, v)
		}
	}
	return l, err
}

// rowVM is one row of the list with what its actions need.
type rowVM struct {
	SessionVM
	Agent     string
	Current   int64
	TakeFocus bool
}

func row(l ListVM, s SessionVM) rowVM { return rowVM{s, l.Agent, l.Current, s.ID == l.Focus} }

// Shown is the session the page shows, nil for a new one.
func (l ListVM) Shown() *SessionVM {
	for _, s := range append(append([]SessionVM{}, l.Live...), l.Archived...) {
		if s.ID == l.Current {
			return &s
		}
	}
	return nil
}

// Look: the page shows a session the deputy-owner opened for alerts.
func (l ListVM) Look() bool {
	s := l.Shown()
	return s != nil && s.Look
}

// owned: the change was refused because the session is not the user's to change.
func owned(err error) bool {
	return errors.Is(err, chat.ErrNotYours) || errors.Is(err, chat.ErrSchedule) || errors.Is(err, chat.ErrLook)
}

// refuse answers for a change that was not made: another's session is not there.
func refuse(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, chat.ErrNotYours):
		http.NotFound(w, r)
	case errors.Is(err, chat.ErrSchedule), errors.Is(err, chat.ErrLook):
		http.Error(w, err.Error(), http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusConflict)
	}
}

// one is target for a route that changes one stored session.
func (c *C) one(w http.ResponseWriter, r *http.Request, u *core.User) (agent string, chatID int64, ok bool) {
	agent, chatID, ok = c.target(w, r, u)
	if ok && chatID == 0 {
		http.NotFound(w, r)
		return "", 0, false
	}
	return agent, chatID, ok
}

func (c *C) blank(w http.ResponseWriter, r *http.Request, u *core.User) {
	agent, _, ok := c.target(w, r, u)
	if !ok {
		return
	}
	vm, err := c.threadVM(r.Context(), u, agent, 0, false, "")
	if err != nil {
		vm.Error = err.Error()
	}
	c.Core.Render(w, r, u, 200, Page(c.tpl, vm))
}

// writeThread answers with the thread and, out of band, the list of sessions: the Chat page's, or the head of the pane. What went wrong is said above the field, and text that was not sent stays
// in the field.
func (c *C) writeThread(w http.ResponseWriter, r *http.Request, u *core.User, agent string, chatID int64, serr error, did threadDid) {
	vm, err := c.threadVM(r.Context(), u, agent, chatID, false, prefix(r))
	if err != nil {
		vm.Error = err.Error()
	}
	if serr != nil {
		vm.Error = serr.Error()
		vm.Picked = r.PostFormValue("about")
	}
	vm.Sent, vm.Started = serr == nil && did.send, serr == nil && did.start
	if !vm.Sent {
		vm.Draft = r.PostFormValue("text")
	}
	vm.ToField = true // whatever was pressed is gone with the old thread: the keyboard goes on in the field
	list, beside := "sessions", any(&vm.List)
	if vm.X != "" {
		vm.At = c.pageRef(r.Context(), r.FormValue("page"), r.FormValue("title"))
		if chatID != 0 {
			remember(w, r, chatID)
		}
		vm.HeadOOB = true
		list, beside = "pane_head", vm
	} else {
		vm.List.OOB = true
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(c.render("thread", vm) + c.render(list, beside)))
}

// threadDid is what the request did: it sent a message (the field is empty after it), or that message started the session.
type threadDid struct{ send, start bool }

// start is the first message of a new session: the session is made with it.
func (c *C) start(w http.ResponseWriter, r *http.Request, u *core.User) {
	agent, _, ok := c.target(w, r, u)
	if !ok {
		return
	}
	ups, err := uploads(w, r, c.maxUpload())
	var id int64
	if err == nil {
		var about int64
		if v := r.FormValue("about"); v != "" {
			about, err = strconv.ParseInt(v, 10, 64)
		}
		if err == nil {
			id, _, err = c.Chats.StartAbout(r.Context(), agent, u.ID, r.FormValue("key"), r.FormValue("text"), about, c.sentFrom(r, u), ups...)
		}
	}
	if id != 0 && prefix(r) == "" { // the pane leaves the page's address as it is
		w.Header().Set("HX-Push-Url", "/chat/"+agent+"/"+strconv.FormatInt(id, 10))
	}
	c.writeThread(w, r, u, agent, id, err, threadDid{send: true, start: true})
}

// current is the session the page shows, as the list's requests carry it.
func current(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.FormValue("on"), 10, 64)
	return id
}

func (c *C) writeList(w http.ResponseWriter, r *http.Request, u *core.User, agent string, focus int64) {
	l, err := c.sessions(r.Context(), u, agent, current(r))
	if err != nil {
		refuse(w, r, err)
		return
	}
	l.Focus = focus
	for _, s := range l.Archived {
		l.Unfolded = l.Unfolded || s.ID == focus
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(c.render("sessions", l)))
}

func (c *C) list(w http.ResponseWriter, r *http.Request, u *core.User) {
	agent, _, ok := c.target(w, r, u)
	if !ok {
		return
	}
	focus, _ := strconv.ParseInt(r.FormValue("focus"), 10, 64)
	c.writeList(w, r, u, agent, focus)
}

// session is one session of the list, one a person may change.
func (c *C) session(ctx context.Context, u *core.User, agent string, chatID int64) (SessionVM, error) {
	l, err := c.sessions(ctx, u, agent, chatID)
	if err != nil {
		return SessionVM{}, err
	}
	s := l.Shown()
	switch {
	case s == nil:
		return SessionVM{}, chat.ErrNotYours
	case s.Schedule:
		return SessionVM{}, chat.ErrSchedule
	case s.Look:
		return SessionVM{}, chat.ErrLook
	}
	return *s, nil
}

func (c *C) renameForm(w http.ResponseWriter, r *http.Request, u *core.User) {
	agent, chatID, ok := c.one(w, r, u)
	if !ok {
		return
	}
	s, err := c.session(r.Context(), u, agent, chatID)
	if err != nil {
		refuse(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(c.render("rename", struct {
		SessionVM
		Agent   string
		Current int64
	}{s, agent, current(r)})))
}

func (c *C) rename(w http.ResponseWriter, r *http.Request, u *core.User) {
	agent, chatID, ok := c.one(w, r, u)
	if !ok {
		return
	}
	if err := c.Chats.Rename(r.Context(), chatID, u.ID, r.FormValue("title")); err != nil {
		refuse(w, r, err)
		return
	}
	c.writeList(w, r, u, agent, chatID)
}

func (c *C) deleteQuestion(w http.ResponseWriter, r *http.Request, u *core.User) {
	agent, chatID, ok := c.one(w, r, u)
	if !ok {
		return
	}
	s, err := c.session(r.Context(), u, agent, chatID)
	if err != nil {
		refuse(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(c.render("delete_question", DeleteVM{Agent: agent, Label: s.Label, ID: chatID, Current: current(r), Deploy: deployCopies,
		Daily: c.Chats.Limit(r.Context(), "backup_keep_daily", 14), Weekly: c.Chats.Limit(r.Context(), "backup_keep_weekly", 8)})))
}

// delete removes the session; the page then shows what was open, or the agent's empty chat when that was the one deleted.
func (c *C) delete(w http.ResponseWriter, r *http.Request, u *core.User) {
	agent, chatID, ok := c.one(w, r, u)
	if !ok {
		return
	}
	on := current(r)
	if err := c.Chats.Delete(r.Context(), chatID, u.ID); err != nil {
		if owned(err) {
			refuse(w, r, err)
			return
		}
		vm, verr := c.threadVM(r.Context(), u, agent, chatID, false, "")
		if verr != nil {
			refuse(w, r, verr)
			return
		}
		vm.Error = err.Error()
		c.Core.Render(w, r, u, http.StatusConflict, Page(c.tpl, vm))
		return
	}
	to := "/chat/" + agent + "/new"
	if on != 0 && on != chatID {
		to = "/chat/" + agent + "/" + strconv.FormatInt(on, 10)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (c *C) stop(w http.ResponseWriter, r *http.Request, u *core.User) {
	if c.gone(w, r, u) {
		return
	}
	agent, chatID, ok := c.one(w, r, u)
	if !ok {
		return
	}
	err := c.Chats.Stop(r.Context(), chatID, u.ID)
	if owned(err) {
		refuse(w, r, err)
		return
	}
	c.writeThread(w, r, u, agent, chatID, err, threadDid{})
}

func (c *C) end(w http.ResponseWriter, r *http.Request, u *core.User) {
	if c.gone(w, r, u) {
		return
	}
	agent, chatID, ok := c.one(w, r, u)
	if !ok {
		return
	}
	err := c.Chats.End(r.Context(), chatID, u.ID)
	if owned(err) {
		refuse(w, r, err)
		return
	}
	c.writeThread(w, r, u, agent, chatID, err, threadDid{})
}

const sessionTplText = `
{{define "thread_page"}}<div class="chatwrap"><div class="cl offcanvas-md offcanvas-start" id="chat-side" tabindex="-1" aria-label="Sessions"><div class="offcanvas-header d-md-none"><h2 class="offcanvas-title h6">Sessions</h2><button type="button" class="btn-close" data-bs-dismiss="offcanvas" data-bs-target="#chat-side" aria-label="Close"></button></div>{{range .Agents}}{{if .On}}<a class="cr on" href="/chat/{{.Name}}">{{av .Name "m"}}<div class="grow" style="min-width:0"><div class="b sm">{{.Name}}</div><small>{{$.Model}}</small></div></a>{{template "sessions" $.List}}{{else}}<a class="cr" href="/chat/{{.Name}}">{{av .Name "m"}}<div class="grow" style="min-width:0"><div class="b sm">{{.Name}}</div></div></a>{{end}}{{end}}</div>{{template "thread" .}}<div class="modal fade" id="session-modal" tabindex="-1" aria-labelledby="session-modal-title" aria-hidden="true"><div class="modal-dialog"><div class="modal-content" id="session-modal-content"></div></div></div></div>{{end}}

{{define "sessions"}}<div class="cs" id="sessions"{{if .OOB}} hx-swap-oob="true"{{end}}>{{range .Live}}{{template "session_row" (row $ .)}}{{end}}<a class="btn btn-sm btn-outline-secondary cs-new" id="new-session" href="/chat/{{.Agent}}/new">New session</a>{{if .Archived}}<details class="cs-arch" id="archived"{{if .Unfolded}} open{{end}}><summary>Archived ({{len .Archived}})</summary>{{range .Archived}}{{template "session_row" (row $ .)}}{{end}}</details>{{end}}</div>{{end}}

{{define "session_row"}}<div class="cs-row{{if .On}} on{{end}}" data-session="{{.ID}}"><a class="cs-i" href="/chat/{{.Agent}}/{{.ID}}"{{if .On}} aria-current="page"{{end}}><span class="cs-t"><span class="cs-l">{{.Label}}</span><small>{{.Date}}</small></span>{{with .Project}}<small class="cs-why">About project {{.}}</small>{{end}}{{if .Schedule}}<small class="cs-why">Made by a schedule, which owns it</small>{{end}}{{if .Look}}<small class="cs-why">Opened for alerts by the deputy-owner</small>{{end}}{{if .Why}}<small class="cs-why">{{.Why}}{{if .Deletes}}. {{.Deletes}}{{end}}</small>{{end}}</a>{{if not (or .Schedule .Look)}}<div class="dropdown"><button type="button" class="cs-m" id="session-menu-{{.ID}}" data-bs-toggle="dropdown" data-bs-popper-config='{"strategy":"fixed"}' aria-expanded="false" aria-label="Actions for session {{.Label}}"{{if .TakeFocus}} autofocus{{end}}>{{ic "more"}}</button><ul class="dropdown-menu"><li><button type="button" class="dropdown-item" data-rename aria-label="Rename session {{.Label}}" hx-get="/chat/{{.Agent}}/{{.ID}}/rename?on={{.Current}}" hx-target="closest .cs-row" hx-swap="outerHTML">Rename</button></li><li><button type="button" class="dropdown-item text-danger" aria-label="Delete session {{.Label}}" data-bs-toggle="modal" data-bs-target="#session-modal" hx-get="/chat/{{.Agent}}/{{.ID}}/delete?on={{.Current}}" hx-target="#session-modal-content">Delete</button></li></ul></div>{{end}}</div>{{end}}

{{define "rename"}}<form class="cs-row cs-ren" data-session="{{.ID}}" hx-post="/chat/{{.Agent}}/{{.ID}}/rename" hx-target="#sessions" hx-swap="outerHTML"><input type="hidden" name="on" value="{{.Current}}"><input class="form-control form-control-sm" id="session-title" name="title" value="{{.Title}}" maxlength="80" placeholder="{{.Label}}" aria-label="Name of session {{.Label}}" autocomplete="off" autofocus><button class="btn btn-sm btn-primary">Save</button><button type="button" class="btn btn-sm btn-outline-secondary" data-cancel hx-get="/chat/{{.Agent}}/sessions?on={{.Current}}&focus={{.ID}}" hx-target="#sessions" hx-swap="outerHTML">Cancel</button></form>{{end}}

{{define "delete_question"}}<div class="modal-header"><h1 class="modal-title fs-5" id="session-modal-title">Delete session “{{.Label}}”?</h1><button type="button" class="btn-close" data-bs-dismiss="modal" aria-label="Close"></button></div><div class="modal-body small"><p class="mb-2">Deleted now, and not to be undone here: its messages, answers and pictures, its research questions and answers, the agent’s workspace of this session, and the logs, transcripts, given messages, evidence and tool calls of its runs.</p><p class="mb-2">Stays: the record of each run (agent, model, times, cost, status), and any card, memory note, check result or History line it made.</p><p class="mb-0">The workspace, the run folders and the pictures go to the trash at the next clean-up and are wiped after 14 days, or sooner when the disk is nearly full, but never within the first 24 hours. Backups made before now hold the session until they drop out: {{.Daily}} daily and {{.Weekly}} weekly copies are kept, and the {{.Deploy}} newest made at a deploy.</p></div><div class="modal-footer"><button type="button" class="btn btn-outline-secondary" data-bs-dismiss="modal">Cancel</button><form method="post" action="/chat/{{.Agent}}/{{.ID}}/delete"><input type="hidden" name="on" value="{{.Current}}"><button class="btn btn-danger" id="delete-session">Delete session</button></form></div>{{end}}

`
