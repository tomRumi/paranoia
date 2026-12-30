package core

import (
	"fmt"
	"html/template"
	"net/http"
	"strings"
)

// icon, status and avatar helpers: the mockup's own line icons and status circles, as server-side HTML.

// Icon is an inline svg of the mockup's icon set. Unknown names give an empty icon.
func Icon(name string, class ...string) template.HTML {
	return template.HTML(fmt.Sprintf(`<svg class="i %s" viewBox="0 0 24 24" aria-hidden="true">%s</svg>`, strings.Join(class, " "), iconPaths[name]))
}

// IconPath is the inner svg of an icon, for places that draw their own svg element.
func IconPath(name string) template.HTML { return template.HTML(iconPaths[name]) }

// Status draws the mockup's status circle for a kind: backlog, todo, refine, plan, build, test, publish, done, ok, blocked, failed, cancelled, parked, waiting, running, queued.
func Status(kind string, size int) template.HTML {
	s := fmt.Sprintf("width:%dpx;height:%dpx;flex:none;display:block", size, size)
	o := func(x string) template.HTML {
		return template.HTML(fmt.Sprintf(`<svg viewBox="0 0 16 16" style="%s" aria-hidden="true">%s</svg>`, s, x))
	}
	circ := func(stroke string) string {
		return `<circle cx="8" cy="8" r="6" fill="none" stroke="var(--` + stroke + `)" stroke-width="1.5"/>`
	}
	switch kind {
	case "backlog":
		return o(`<circle cx="8" cy="8" r="6" fill="none" stroke="var(--faint)" stroke-width="1.4" stroke-dasharray="2 2.200"/>`)
	case "todo":
		return o(circ("muted"))
	case "refine":
		return o(circ("muted") + `<path d="M8 8V4a4 4 0 0 1 4 4z" fill="var(--muted)"/>`)
	case "plan":
		return o(circ("info") + `<path d="M8 4a4 4 0 0 1 0 8z" fill="var(--info)"/>`)
	case "build", "progress":
		return o(circ("warn") + `<path d="M8 4a4 4 0 0 1 0 8z" fill="var(--warn)"/>`)
	case "test", "review":
		return o(circ("ok") + `<circle cx="8" cy="8" r="3" fill="var(--ok)"/>`)
	case "publish":
		return o(circ("high") + `<circle cx="8" cy="8" r="3" fill="var(--high)"/>`)
	case "done":
		return o(`<circle cx="8" cy="8" r="7" fill="var(--info)"/><path d="m5 8.200 2.100 2.100L11 6.200" fill="none" stroke="var(--surface)" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/>`)
	case "ok":
		return o(`<circle cx="8" cy="8" r="7" fill="var(--ok)"/><path d="m5 8.200 2.100 2.100L11 6.200" fill="none" stroke="var(--surface)" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/>`)
	case "blocked", "failed":
		return o(circ("bad") + `<path d="m3.800 3.800 8.400 8.400" stroke="var(--bad)" stroke-width="1.5"/>`)
	case "cancelled":
		return o(circ("faint") + `<path d="m6 6 4 4M10 6l-4 4" stroke="var(--faint)" stroke-width="1.400" stroke-linecap="round"/>`)
	case "parked":
		return o(circ("faint") + `<path d="M6.500 5.800v4.400M9.500 5.800v4.400" stroke="var(--faint)" stroke-width="1.500" stroke-linecap="round"/>`)
	case "waiting":
		return o(circ("high") + `<path d="M8 5v3.300l2 1.200" fill="none" stroke="var(--high)" stroke-width="1.400" stroke-linecap="round"/>`)
	case "running":
		// the turning ring is the <g>, not the <svg>: a turned box is wider than its layout box (a 14 px square at 45 degrees is 3 px wider each side), which made the box it sat at the edge of scroll sideways
		return template.HTML(fmt.Sprintf(`<svg viewBox="0 0 16 16" style="%s" aria-hidden="true"><g class="spin"><circle cx="8" cy="8" r="6" fill="none" stroke="var(--border3)" stroke-width="1.6"/><path d="M8 2a6 6 0 1 1-6 6" fill="none" stroke="var(--warn)" stroke-width="1.8" stroke-linecap="round"/></g></svg>`, s))
	case "queued":
		return o(circ("faint") + `<circle cx="8" cy="8" r="1.200" fill="var(--faint)"/>`)
	}
	return o(circ("faint"))
}

var inits = map[string]string{"deputy-owner": "DO", "architect": "AR", "engineer": "EN", "reviewer": "RE", "tester": "TE", "itsec": "IS", "owner": "O", "system": "SY"}

// Avatar is the initials circle; pres adds the presence dot (working or idle).
func Avatar(name, size, presence string) template.HTML {
	i := inits[name]
	if i == "" && name != "" {
		i = strings.ToUpper(name[:1])
	}
	dot := ""
	if presence != "" {
		dot = `<i class="p-` + presence + `"></i>`
	}
	return template.HTML(fmt.Sprintf(`<span class="av %s" title="%s">%s%s</span>`, size, template.HTMLEscapeString(name), template.HTMLEscapeString(i), dot))
}

var funcs = template.FuncMap{
	"ic": func(n string) template.HTML { return Icon(n) },
	"st": func(k string, sz ...int) template.HTML {
		n := 14
		if len(sz) > 0 {
			n = sz[0]
		}
		return Status(k, n)
	},
	"av": func(n string, a ...string) template.HTML {
		sz, pres := "", ""
		if len(a) > 0 {
			sz = a[0]
		}
		if len(a) > 1 {
			pres = a[1]
		}
		return Avatar(n, sz, pres)
	},
	"table":     TableHTML,
	"help":      Help,
	"groupBare": func() string { return groupBare },
	"navCtx":    func(n navItem, on string) navCell { return navCell{n, n.Key == on} },
}

// Help is the ? button of a page: the explanation that would crowd the page opens in a popover (Bootstrap's, started in app.js); the page keeps at most one line of intro.
func Help(text string) template.HTML {
	return template.HTML(`<button type="button" class="btn btn-sm btn-link p-0 text-body-secondary" data-bs-toggle="popover" data-bs-trigger="focus" data-bs-placement="bottom" data-bs-content="` + template.HTMLEscapeString(text) + `" aria-label="What is this?">?</button>`)
}

// navCell is one sidebar link as its template draws it: the item and whether it is the current one.
type navCell struct {
	navItem
	On bool
}

// Funcs returns the template functions of the shell for screens that parse their own templates.
func Funcs() template.FuncMap { return funcs }

// Crumb is one part of the page header's trail.
type Crumb struct {
	Label, Href string
	HTML        template.HTML
	Last        bool
}

// InboxListSQL is the one definition of "listed in the Inbox" (open, and not a notice), over ao.inbox_items aliased i: the Inbox list, its next-item jump and the sidebar total read it.
const InboxListSQL = `i.status='open' AND i.kind<>'notice'`

// OwnerOpenSQL is the one definition of "waits on the owner", over ao.inbox_items aliased i: an open gate approval or engine decision, or an open agent question that can be answered NOW.
// A question can be answered only once its card waits for the owner (engine answer: waiting_owner); while the agent is still in its turn the question is open but not waiting on anyone.
// On a Checks step a check's question can be answered as soon as that check's own run is parked: the card goes on running the other checks.
// A question with no card (a run without one) cannot be answered in the app yet (no answer path), so it is open but waits on nobody here; the board strip names it without a link. The board pill, the strip, the card page, the tile link and the sidebar all read this.
const OwnerOpenSQL = `i.status='open' AND (i.kind IN ('approval','decision') OR (i.kind='question' AND EXISTS (SELECT 1 FROM ao.cards qc WHERE qc.id=i.card_id AND (qc.state='waiting_owner' OR EXISTS (SELECT 1 FROM ao.runs qr, ao.workflow_versions qv WHERE qr.id=i.run_id AND qr.status='parked' AND qv.id=qc.workflow_version_id AND qv.graph->'nodes' @> jsonb_build_array(jsonb_build_object('id', qc.engine_node, 'type', 'checks')))))))`

// WaitingCallSQL is the one definition of "a held call waits for this owner's Do it" (PAR-186), after FROM: $1 is the user; a schedule's session and an alert look's are every owner's, as in chat.Owns. It is read only for a
// user who may decide. The Inbox shows one line per session; the line goes when nothing in it is pending: decided, or dropped because the session ended or its project was archived.
const WaitingCallSQL = `ao.proposals p JOIN ao.chats c ON c.id=p.chat_id WHERE p.status='pending' AND p.kind<>'note' AND (c.created_by=$1 OR c.schedule_id IS NOT NULL OR c.looks_at_alerts)`

type navItem struct {
	Group, Key, Label, Icon, Href string
	Paths                         []string
	Live, Foot                    bool // Foot: drawn in the sidebar's footer, outside the groups
	Count, Decide                 int  // Count: every open Inbox item; Decide: those that wait on the owner (OwnerOpenSQL)
}

// Page is what a screen hands the shell.
type Page struct {
	Title     string
	Crumbs    []Crumb
	Count     int
	Actions   template.HTML
	Body      template.HTML
	BodyClass string
}

type shellData struct {
	Page
	User       string
	Nav        []navItem
	InboxCount int
	Paused     bool // the Pause switch is on: a banner on every page says so, with the Resume button for the owner
	CanResume  bool
	Here       string
	Sheets     []string  // the screens' own stylesheets (Stylesheet)
	NavOn      string    // the sidebar item the path is in (navOn)
	Tabs       []Tab     // the sub-nav of the section the path is in (ProjectTabs)
	Pane       *paneData // the side pane; nil where this page has none
}

// Render writes a full page inside the shell (sidebar, header, phone bar).
func (s *Server) Render(w http.ResponseWriter, r *http.Request, u *User, status int, p Page) {
	var inbox, decide int
	s.DB.QueryRow(r.Context(), `SELECT count(*), count(*) FILTER (WHERE `+OwnerOpenSQL+`) FROM ao.inbox_items i WHERE `+InboxListSQL).Scan(&inbox, &decide)
	if !u.CanDecide() { // what waits on the owner is not a member's to see (nor to decide)
		decide = 0
	} else {
		var calls int
		s.DB.QueryRow(r.Context(), `SELECT count(DISTINCT p.chat_id) FROM `+WaitingCallSQL, u.ID).Scan(&calls)
		inbox, decide = inbox+calls, decide+calls
	}
	if len(p.Crumbs) > 0 {
		p.Crumbs[len(p.Crumbs)-1].Last = true
	}
	var paused bool
	s.DB.QueryRow(r.Context(), `SELECT coalesce((SELECT value::text='true' FROM ao.settings WHERE key='paused'),false)`).Scan(&paused)
	var system bool
	if slug, ok := strings.CutPrefix(r.URL.Path, "/projects/"); ok {
		slug, _, _ = strings.Cut(slug, "/")
		s.DB.QueryRow(r.Context(), `SELECT kind='system' FROM ao.projects WHERE slug=$1`, slug).Scan(&system)
	}
	tabs := ProjectTabs(r.URL.Path, system)
	d := shellData{Page: p, NavOn: navOn(r.URL.Path), User: u.Login, InboxCount: inbox, Paused: paused, CanResume: u.CanDecide(), Here: r.URL.Path, Nav: s.navFor(u, inbox, decide), Sheets: s.sheets, Tabs: tabs, Pane: s.paneFor(r, u, p.Title)}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := s.tpl.ExecuteTemplate(w, "shell", d); err != nil {
		fmt.Fprintln(w, "template error", err)
	}
}

// Fragment writes a template of the shell's set without the shell (htmx answers).
func (s *Server) Plain(w http.ResponseWriter, status int, html template.HTML) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprint(w, html)
}

// Login-page and error use the plain head and foot.
func (s *Server) renderSimple(w http.ResponseWriter, status int, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := s.tpl.ExecuteTemplate(w, name, data); err != nil {
		fmt.Fprintln(w, "template error", err)
	}
}
