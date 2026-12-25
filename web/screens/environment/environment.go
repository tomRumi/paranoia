// Package environment holds the parts of a project's environment (design v3 structure slice 4): a project's Container, Websites and Secrets tabs, each its own form that saves its
// part as one new version of the project's runtime config (the restore history stays), and Resources → Defaults for new projects, where the template's and the system project's
// environment keep every part in one form. The old addresses (/projects/{slug}/environment, /environments, /environments/{name}) answer a redirect to the page that holds the part now.
// The screen reaches the database only through its service (ci/gates/screens-no-sql.sh).
package environment

import (
	"bytes"
	"embed"
	"html/template"
	"net/http"
	"strconv"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	envsvc "agent_orchestrator/pkg/service/environment"
	"agent_orchestrator/web/core"
)

//go:embed templates/*.html
var tplFS embed.FS

// Deps are what the screen needs: the shell and the service.
type Deps struct {
	Core *core.Server
	Env  *envsvc.Service
}

type handler = func(http.ResponseWriter, *http.Request, *core.User)

// S holds the screen.
type S struct {
	Deps
	tpl    *template.Template
	render func(w http.ResponseWriter, r *http.Request, u *core.User, status int, p core.Page) // the shell's Render; a test's own
}

func newS(d Deps, render func(http.ResponseWriter, *http.Request, *core.User, int, core.Page)) *S {
	return &S{Deps: d, render: render, tpl: template.Must(template.New("").Funcs(core.Funcs()).Funcs(template.FuncMap{"why": whyWords, "from": fromWords, "fromTarget": fromTarget, "lines": lines, "cacheLines": cacheLines}).ParseFS(tplFS, "templates/*.html"))}
}

// Register adds the routes to the shell's mux.
func Register(d Deps) *S {
	s := newS(d, d.Core.Render)
	s.routes(d.Core.Mux, d.Core.Auth)
	d.Core.AddSection(core.SectionDef{Slot: core.SlotRun, Order: 5, Name: "What this run got", Draw: s.runSection})
	return s
}

// tab is one of a project's pages that hold a part of its environment.
type tab struct {
	Name, Title, Intro string
	Part               envsvc.Part
}

var tabs = []tab{
	{"container", "Container", "What every run of this project runs in: its image and limits, the tool servers and skills it is given.", envsvc.PartContainer},
	{"websites", "Websites", "The websites the agents may open. Every other website is refused.", envsvc.PartWebsites},
	{"secrets", "Secrets", "The secret files and keys a run is given. A value is never shown or typed here.", envsvc.PartSecrets},
}

func (s *S) routes(m *http.ServeMux, auth func(bool, handler) http.HandlerFunc) {
	for _, t := range tabs {
		m.HandleFunc("GET /projects/{slug}/"+t.Name, auth(true, s.tabPage(t)))
		m.HandleFunc("POST /projects/{slug}/"+t.Name, auth(false, s.owner(s.tabSave(t))))
	}
	m.HandleFunc("GET /projects/{slug}/environment/plan", auth(true, s.plans))
	m.HandleFunc("POST /projects/{slug}/environment/image/pin", auth(false, s.owner(s.pin)))
	// Resources → Defaults for new projects: the template's environment, and the system project's by its name
	m.HandleFunc("GET /integrations/defaults", auth(true, s.defaults))
	m.HandleFunc("POST /integrations/defaults", auth(false, s.owner(s.defaultsSave)))
	m.HandleFunc("GET /integrations/defaults/{name}", auth(true, s.defaults))
	m.HandleFunc("POST /integrations/defaults/{name}", auth(false, s.owner(s.defaultsSave)))
	// the old addresses: a bookmark or a link lands on the page that holds the part now; a post of the old forms is refused by the page it lands on (it carries no base version of that tab)
	m.HandleFunc("GET /projects/{slug}/environment", auth(true, func(w http.ResponseWriter, r *http.Request, _ *core.User) {
		http.Redirect(w, r, envsvc.ContainerHref(r.PathValue("slug")), http.StatusPermanentRedirect)
	}))
	m.HandleFunc("POST /projects/{slug}/mcp/slot", auth(false, func(w http.ResponseWriter, r *http.Request, _ *core.User) {
		http.Redirect(w, r, envsvc.ContainerHref(r.PathValue("slug")), http.StatusPermanentRedirect)
	}))
	m.HandleFunc("GET /environments", auth(true, func(w http.ResponseWriter, r *http.Request, _ *core.User) {
		http.Redirect(w, r, envsvc.DefaultsHref(""), http.StatusPermanentRedirect)
	}))
	m.HandleFunc("GET /environments/{name}", auth(true, s.oldName))
	m.HandleFunc("POST /environments/{name}", auth(false, s.oldName))
}

// oldName answers an environment by its name, as /environments/{name} did: a redirect to the page that edits it now (a project's Container tab, Defaults for the template and the system project's).
func (s *S) oldName(w http.ResponseWriter, r *http.Request, _ *core.User) {
	c, err := s.Env.Find(r.Context(), envsvc.Ref{Name: r.PathValue("name")})
	if err != nil {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, envsvc.Home(c), http.StatusPermanentRedirect)
}

// owner wraps a save: only the owner role changes what runs get (design 12).
func (s *S) owner(next handler) handler {
	return func(w http.ResponseWriter, r *http.Request, u *core.User) {
		if !u.CanDecide() {
			http.Error(w, "Only the owner can change an environment.", http.StatusForbidden)
			return
		}
		r.ParseForm()
		next(w, r, u)
	}
}

// refOf is the environment of the page's project, or of the one the defaults page names (no name: the template).
func refOf(r *http.Request) envsvc.Ref {
	if slug := r.PathValue("slug"); slug != "" {
		return envsvc.Ref{Project: slug}
	}
	if n := r.PathValue("name"); n != "" {
		return envsvc.Ref{Name: n}
	}
	return envsvc.Ref{Name: environment.KindTemplate}
}

func (s *S) tabPage(t tab) handler {
	return func(w http.ResponseWriter, r *http.Request, u *core.User) { s.show(w, r, u, 200, "", &t) }
}

func (s *S) tabSave(t tab) handler {
	return func(w http.ResponseWriter, r *http.Request, u *core.User) {
		v, err := s.Env.SavePart(r.Context(), u.ID, refOf(r), t.Part, inputOf(r.PostForm))
		if err != nil {
			code, text := refusalOf(err)
			s.show(w, r, u, code, text, &t)
			return
		}
		http.Redirect(w, r, r.URL.Path+"?saved="+strconv.Itoa(v), http.StatusSeeOther)
	}
}

func (s *S) defaults(w http.ResponseWriter, r *http.Request, u *core.User) {
	if n := r.PathValue("name"); n == environment.KindTemplate { // the template has the one address
		http.Redirect(w, r, envsvc.DefaultsHref(""), http.StatusPermanentRedirect)
		return
	}
	s.show(w, r, u, 200, "", nil)
}

func (s *S) defaultsSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	v, err := s.Env.Save(r.Context(), u.ID, refOf(r), inputOf(r.PostForm))
	if err != nil {
		code, text := refusalOf(err)
		s.show(w, r, u, code, text, nil)
		return
	}
	http.Redirect(w, r, r.URL.Path+"?saved="+strconv.Itoa(v), http.StatusSeeOther)
}

// show draws a project's tab (t) or the defaults page (nil); after a refusal it keeps what was typed in the fields the page owns.
func (s *S) show(w http.ResponseWriter, r *http.Request, u *core.User, status int, refusal string, t *tab) {
	f, err := s.Env.Form(r.Context(), refOf(r))
	if err != nil {
		s.missing(w, r, u, err)
		return
	}
	if t != nil && !f.Workflow { // the system project's environment has no tabs
		http.Redirect(w, r, f.Home, http.StatusPermanentRedirect)
		return
	}
	if t == nil && f.Workflow { // a project's has no defaults page
		http.Redirect(w, r, f.Home, http.StatusPermanentRedirect)
		return
	}
	egress := egressText(f)
	if refusal != "" && r.PostForm.Has("base_version") {
		keepTyped(&f, r.PostForm)
		egress = r.PostForm.Get("egress")
	}
	data := map[string]any{"F": f, "Egress": egress, "CanEdit": u.CanDecide(), "Refusal": refusal, "Saved": r.URL.Query().Get("saved"), "None": envsvc.NoneChoice, "Missing": envsvc.Missing(f.Summary), "Tab": t}
	title, crumbs, body := f.Env.Name+" environment", []core.Crumb{{Label: "Resources"}, {Label: "Defaults for new projects"}}, "environment"
	if f.Env.Kind != environment.KindTemplate {
		crumbs = []core.Crumb{{Label: "Resources"}, {Label: "Defaults for new projects", Href: envsvc.DefaultsHref("")}, {Label: f.Env.Name}}
	} else {
		title = "Defaults for new projects"
	}
	if t != nil {
		title, body = f.Env.Project+": "+t.Title, "etab"
		crumbs = []core.Crumb{{Label: "Projects", Href: "/projects"}, {Label: f.Env.Project, Href: "/projects/" + f.Env.Project}, {Label: t.Title}}
	}
	s.render(w, r, u, status, core.Page{Title: title, Crumbs: crumbs, Body: s.body(body, data)})
}

// missing answers for an environment that is not there: in words with the next step where its page should be (Service.Missing), else a 404.
func (s *S) missing(w http.ResponseWriter, r *http.Request, u *core.User, err error) {
	code, text := refusalOf(err)
	if code == 404 {
		words, ok := s.Env.Missing(r.Context(), refOf(r))
		if !ok {
			http.NotFound(w, r)
			return
		}
		code, text = 200, words
	}
	s.render(w, r, u, code, core.Page{Title: "Container", Crumbs: []core.Crumb{{Label: "Container"}}, Body: s.body("missing", map[string]any{"Message": text})})
}

func refusalOf(err error) (int, string) {
	if rf, ok := err.(contract.Refusal); ok {
		return rf.Code, rf.Text
	}
	return 500, err.Error()
}

// pin makes an image on this box the project's (the Image page's "Use an image on this box"); a refusal is shown on the Container tab, which holds the image.
func (s *S) pin(w http.ResponseWriter, r *http.Request, u *core.User) {
	slug := r.PathValue("slug")
	v, err := s.Env.PinImage(r.Context(), u.ID, slug, r.PostForm.Get("image_ref"))
	if err != nil {
		code, text := refusalOf(err)
		r.URL.Path = envsvc.ContainerHref(slug)
		s.show(w, r, u, code, "Image not pinned: "+text, &tabs[0])
		return
	}
	http.Redirect(w, r, envsvc.ImageHref(slug)+"?pinned="+strconv.Itoa(v), http.StatusSeeOther)
}

func (s *S) body(name string, data any) template.HTML {
	var b bytes.Buffer
	if err := s.tpl.ExecuteTemplate(&b, name, data); err != nil {
		return template.HTML("<pre>template error: " + template.HTMLEscapeString(err.Error()) + "</pre>")
	}
	return template.HTML(b.String())
}
