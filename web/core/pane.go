package core

import (
	"context"
	"html/template"
	"net/http"
	"strings"
)

// The side pane beside every shell page: one screen registers it, the shell draws the button and the Bootstrap offcanvas around what the screen draws.

// The pane's cookies: PaneCookie is "1" while the pane is open (web/static/pane.js writes it), PaneAtCookie is what the pane showed last (the screen writes it). Sign out ends both.
const (
	PaneCookie   = "ao_pane"
	PaneAtCookie = "ao_pane_at"
)

// PaneDef is the registration of the pane.
type PaneDef struct {
	Label   string
	Path    string // the screen's own page of the same thing: no button and no pane there
	Allowed func(u *User) bool
	// Draw is the inside of the open pane beside the page r asks for, titled title.
	Draw func(ctx context.Context, u *User, r *http.Request, title string) (template.HTML, error)
}

type paneData struct {
	Label, At, Title string
	Open             bool
	Body             template.HTML
}

// AddPane registers the pane. Call it from a screen's Register; a second pane, a missing field or a call after Handler panics at start.
func (s *Server) AddPane(d PaneDef) {
	s.unsealed("AddPane")
	if s.pane != nil || d.Label == "" || d.Path == "" || d.Allowed == nil || d.Draw == nil {
		panic("core.AddPane: one pane, with every field")
	}
	s.pane = &d
}

// paneFor is the pane of one page: nil where there is none. A closed pane is not drawn inside; it loads when it is opened. A draw that fails, panics or runs past SectionTimeout says so in the pane.
func (s *Server) paneFor(r *http.Request, u *User, title string) *paneData {
	d := s.pane
	if d == nil || !d.Allowed(u) || r.URL.Path == d.Path || strings.HasPrefix(r.URL.Path, d.Path+"/") {
		return nil
	}
	p := &paneData{Label: d.Label, At: r.URL.Path, Title: title}
	if c, err := r.Cookie(PaneCookie); err != nil || c.Value != "1" {
		return p
	}
	p.Open = true
	body, err := guard(r.Context(), "pane", d.Label, r.URL.Path, func(c context.Context) (template.HTML, error) { return d.Draw(c, u, r, title) })
	if err != nil {
		body = template.HTML(`<div class="sm p-3"><span class="spill warn">could not load ` + template.HTMLEscapeString(d.Label) + `; logged</span></div>`)
	}
	p.Body = body
	return p
}

// NavLink is one page of the sidebar.
type NavLink struct{ Label, Href string }

// Pages are the pages the user's sidebar links to, in its order.
func (s *Server) Pages(u *User) []NavLink {
	var out []NavLink
	for _, n := range s.navFor(u, 0, 0) {
		out = append(out, NavLink{n.Label, n.Href})
	}
	return out
}
