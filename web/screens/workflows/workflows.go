// Package workflows is the workflow designer (backlog I8.1, I8.2; mockup routes workflows): the list of the projects' workflows and the templates, a workflow's canvas, who may move what, its versions and
// their differences, Duplicate, and a project's own workflow with Update from template (design fn-projenv 11: each project owns its workflow, copied from a template). The graph of pkg/graph is the only source: the canvas edits it, the server validates it (Check and BindCheck,
// the same rules the engine runs on), and a save is a NEW version, never a change in place (a trigger forbids it). A card pins the version it was placed on, so a save never
// touches a card that is running. Every write is the owner's and leaves a history row.
package workflows

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"html/template"
	"net/http"
	"sort"

	"agent_orchestrator/pkg/contract"
	wfdom "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
	svc "agent_orchestrator/pkg/service/workflows"
	"agent_orchestrator/web/core"
)

//go:embed templates/*.html
var tplFS embed.FS

//go:embed workflows.css
var css []byte

// Deps are what the screen needs: the shell and the service (pkg/service/workflows), whose Ask is nil-safe when the instance has no broker: then a project that names a connector cannot be
// checked, and saying so is a finding.
type Deps struct {
	Core *core.Server
	Svc  *svc.Service
}

// W holds the screens.
type W struct {
	Deps
	tpl *template.Template
}

// Register adds the screens to the shell (web/README.md).
func Register(d Deps) *W {
	w := &W{Deps: d, tpl: template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))}
	m, a := d.Core.Mux, d.Core.Auth
	d.Core.Live("workflows", "/workflows")
	d.Core.Stylesheet("workflows", css)
	m.HandleFunc("GET /workflows", a(true, w.list))
	m.HandleFunc("GET /workflows/{slug}", a(true, w.canvas))
	m.HandleFunc("POST /workflows/new", a(false, w.owner(w.newWorkflow)))
	m.HandleFunc("POST /workflows/{slug}/validate", a(false, w.owner(w.validate)))
	m.HandleFunc("POST /workflows/{slug}/save", a(false, w.owner(w.save)))
	m.HandleFunc("GET /workflows/{slug}/board", a(true, w.board))
	m.HandleFunc("GET /workflows/{slug}/moves", a(true, w.moves))
	m.HandleFunc("POST /workflows/{slug}/moves", a(false, w.owner(w.movesSave)))
	m.HandleFunc("GET /workflows/{slug}/versions", a(true, w.versions))
	m.HandleFunc("POST /workflows/{slug}/duplicate", a(false, w.owner(w.duplicate)))
	m.HandleFunc("POST /workflows/{slug}/restore", a(false, w.owner(w.restore)))
	m.HandleFunc("GET /projects/{slug}/workflow", a(true, w.projectWorkflow))
	m.HandleFunc("GET /projects/{slug}/workflow/update", a(true, w.updatePage))
	m.HandleFunc("POST /projects/{slug}/workflow/update", a(false, w.owner(w.updateSave)))
	return w
}

type handler func(http.ResponseWriter, *http.Request, *core.User)

// owner wraps a write: only the owner changes what runs (design 12). Anyone else gets words; nothing is written.
func (w *W) owner(next handler) handler {
	return func(rw http.ResponseWriter, r *http.Request, u *core.User) {
		if !u.CanDecide() {
			http.Error(rw, "Only the owner can change a workflow.", http.StatusForbidden)
			return
		}
		next(rw, r, u)
	}
}

func (w *W) render(name string, data any) template.HTML {
	var b bytes.Buffer
	if err := w.tpl.ExecuteTemplate(&b, name, data); err != nil {
		return template.HTML("<pre>template error: " + template.HTMLEscapeString(err.Error()) + "</pre>")
	}
	return template.HTML(b.String())
}

// ---- reading a workflow

type wf = wfdom.Workflow

// codeOf is the status and the words of an error a service answered: a refusal of the rules (422, with its findings), a contract refusal, or a failure.
func codeOf(err error) (int, string) {
	var rf wfdom.Refusal
	if errors.As(err, &rf) {
		return http.StatusUnprocessableEntity, rf.Text
	}
	var cr contract.Refusal
	if errors.As(err, &cr) {
		return cr.Code, cr.Text
	}
	return http.StatusInternalServerError, err.Error()
}

// findingsOf is the findings a refusal carries (none for any other error).
func findingsOf(err error) []graph.Finding {
	var rf wfdom.Refusal
	if errors.As(err, &rf) {
		return rf.Findings
	}
	return nil
}

// ---- the list

func (w *W) list(rw http.ResponseWriter, r *http.Request, u *core.User) {
	w.showList(rw, r, u, 200, "", nil)
}

// showList draws the projects' own workflows, the templates (design fn-projenv 11: a project runs its copy, never the template) and the New workflow form (start from nothing, or from a workflow: ?from= preselects it, which is the row's Duplicate).
func (w *W) showList(rw http.ResponseWriter, r *http.Request, u *core.User, status int, text string, f []graph.Finding) {
	rows, err := w.Svc.Templates(r.Context())
	if err != nil {
		http.Error(rw, "database is not answering", 503)
		return
	}
	projects, err := w.Svc.Projects(r.Context())
	if err != nil {
		http.Error(rw, "database is not answering", 503)
		return
	}
	type row struct {
		wfdom.TemplateRow
		Stages, Gates int
	}
	type projectRow struct {
		wfdom.ProjectRow
		Stages, Gates int
	}
	var out []row
	for _, t := range rows {
		x := row{TemplateRow: t}
		x.Stages, x.Gates = stagesAndGates(t.G)
		out = append(out, x)
	}
	var own []projectRow
	for _, p := range projects {
		x := projectRow{ProjectRow: p}
		x.Stages, x.Gates = stagesAndGates(p.G)
		own = append(own, x)
	}
	from := r.FormValue("from")
	data := map[string]any{"Rows": out, "Projects": own, "CanEdit": u.CanDecide(), "From": from, "Refusal": text, "Findings": f, "V": map[string]string{"slug": r.PostFormValue("slug"), "name": r.PostFormValue("name")}}
	w.Core.Render(rw, r, u, status, core.Page{Title: "Workflows", Crumbs: []core.Crumb{{Label: "Workflows"}}, Count: len(own) + len(out),
		Actions: w.render("wf_list_actions", data), Body: w.render("wf_list", data)})
}

// stagesAndGates counts what the list shows of a graph (nil: none).
func stagesAndGates(g *graph.Graph) (stages, gates int) {
	if g == nil {
		return
	}
	for _, n := range g.Nodes {
		switch n.Type {
		case graph.Stage:
			stages++
		case graph.Gate, graph.Checks:
			gates++
		}
	}
	return
}

// header is the part every workflow page shares: crumbs, tabs, version chip, Used by.
func (w *W) header(ctx context.Context, x *wf, tab string) map[string]any {
	used, n := w.Svc.Header(ctx, x)
	return map[string]any{"W": x, "Tab": tab, "Used": used, "Versions": n}
}

func (w *W) page(rw http.ResponseWriter, r *http.Request, u *core.User, status int, x *wf, tab, tpl string, data map[string]any) {
	for k, v := range w.header(r.Context(), x, tab) {
		data[k] = v
	}
	data["CanEdit"], data["Saved"] = u.CanDecide(), r.URL.Query().Get("saved")
	data["Unmarked"] = tab == "canvas" && x.Kind == "project" && x.G != nil && len(x.G.PerCardSteps()) == 0
	crumbs := []core.Crumb{{Label: "Workflows", Href: "/workflows"}, {Label: x.Name}}
	title := x.Name
	if x.Kind == "project" { // a project's own workflow belongs to its project page, and is named by it: its name is the template's
		title = x.Owner + "'s workflow"
		crumbs = []core.Crumb{{Label: "Projects", Href: "/projects"}, {Label: x.Owner, Href: "/projects/" + x.Owner}, {Label: title}}
	}
	w.Core.Render(rw, r, u, status, core.Page{Title: title, Crumbs: crumbs, Actions: w.render("wf_actions", data), Body: w.render(tpl, data)})
}

func sortedSet(m map[string]bool) []string {
	var o []string
	for k := range m {
		o = append(o, k)
	}
	sort.Strings(o)
	return o
}
