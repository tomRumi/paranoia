// Package projects is the minimal New project dialog and the project page (backlog M4.6): the owner gives a slug, a card prefix, a workflow and a kind; one idempotent create step makes the project's
// memory and its place in the vault (pkg/provision); the page shows each step, and a step that failed shows its words and a Retry that runs the same step again. The full Projects screen is Inc 10.
package projects

import (
	"bytes"
	"embed"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	deputyruns "agent_orchestrator/pkg/deputy/runs"
	"agent_orchestrator/pkg/provision"
	envsvc "agent_orchestrator/pkg/service/environment"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/wfbind"
	"agent_orchestrator/web/core"
)

//go:embed templates/*.html
var tplFS embed.FS

// Deps are what the screens need. Prov is nil on an instance without a broker: the dialog then says provisioning is not available instead of making a project without a memory.
type Deps struct {
	Core *core.Server
	DB   *pgxpool.Pool
	Prov *provision.P
	// Vault is the broker's versions for the project's credentials summary; nil on an instance without a broker.
	Vault Vault
	// Catalog lists the connectors installed on the broker (the project's connector is checked against its entry); nil on an instance without a broker, and a project that names a connector then cannot be checked.
	Catalog wfbind.Catalog
	// Purge removes a deleted project's repository, memory and vault entries (the broker's POST /purge); nil on an instance without a broker, which then cannot delete.
	Purge provision.Purger
	// Git moves a deleted project's git copies on this server aside; nil on an install without a git store.
	Git provision.GitCopies
	// Env judges what a run of each step would get: the one place that lists a project's problems (the plan page's). The overview and the list read it; nil, they say it cannot be checked.
	Env *envsvc.Service
	// Targets serves the project's Targets tab; nil: the tab is not registered.
	Targets *svc.Targets
	// Runs is the deputy-owner running a project from card to card; nil: the overview has no box about it.
	Runs *deputyruns.Runs
}

type S struct {
	Deps
	tpl *template.Template
}

func Register(d Deps) *S {
	s := &S{Deps: d, tpl: template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))}
	m, a := d.Core.Mux, d.Core.Auth
	d.Core.Live("projects", "/projects")
	m.HandleFunc("GET /projects", a(true, s.list))
	m.HandleFunc("GET /projects/new", a(true, s.newPage))
	m.HandleFunc("POST /projects/new", a(false, s.create))
	m.HandleFunc("GET /projects/{slug}", a(true, s.page))
	m.HandleFunc("POST /projects/{slug}/retry", a(false, s.retry))
	m.HandleFunc("POST /projects/{slug}/switch-on", a(false, s.switchOn))
	m.HandleFunc("POST /projects/{slug}/archive", a(false, s.lifecycle("archive")))
	m.HandleFunc("POST /projects/{slug}/unarchive", a(false, s.lifecycle("unarchive")))
	m.HandleFunc("POST /projects/{slug}/delete", a(false, s.lifecycle("delete")))
	if d.Runs != nil {
		m.HandleFunc("POST /projects/{slug}/run", a(false, s.runSave))
	}
	if d.Targets != nil {
		m.HandleFunc("GET /projects/{slug}/targets", a(true, s.targetsPage))
		m.HandleFunc("POST /projects/{slug}/targets", a(false, s.targetAdd))
		m.HandleFunc("POST /projects/{slug}/targets/{name}", a(false, s.targetSave))
		m.HandleFunc("POST /projects/{slug}/targets/{name}/check", a(false, s.targetCheck))
		if d.Env != nil {
			m.HandleFunc("POST /projects/{slug}/no-target", a(false, s.noTarget))
		}
	}
	return s
}

func (s *S) body(name string, data any) template.HTML {
	var b bytes.Buffer
	if err := s.tpl.ExecuteTemplate(&b, name, data); err != nil {
		return template.HTML("<pre>template error: " + template.HTMLEscapeString(err.Error()) + "</pre>")
	}
	return template.HTML(b.String())
}

func (s *S) show(w http.ResponseWriter, r *http.Request, u *core.User, status int, title string, crumbs []core.Crumb, tpl string, data map[string]any) {
	data["Title"], data["CanEdit"] = title, u.CanDecide()
	s.Core.Render(w, r, u, status, core.Page{Title: title, Crumbs: append([]core.Crumb{{Label: "Projects", Href: "/projects"}}, crumbs...), Body: s.body(tpl, data)})
}

func (s *S) workflows(r *http.Request) []string {
	out, _ := store.TemplateWorkflows(r.Context(), s.DB)
	return out
}

func (s *S) newPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showNew(w, r, u, 200, "", map[string]string{"kind": "software", "workflow": "software"})
}

func (s *S) showNew(w http.ResponseWriter, r *http.Request, u *core.User, status int, refusal string, v map[string]string) {
	tpls := s.templates(r)
	s.show(w, r, u, status, "New project", []core.Crumb{{Label: "New project"}}, "new", map[string]any{"Refusal": refusal, "V": v, "Workflows": s.workflows(r), "Templates": tpls, "Kinds": kinds, "Available": s.Prov != nil})
}

// create makes the project and provisions it. Whatever the steps found, the owner lands on the project's page, which says what is done and what is not; a refused name stays on the dialog with words.
func (s *S) create(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner can create a project.", http.StatusForbidden)
		return
	}
	r.ParseForm()
	v := map[string]string{"slug": r.PostForm.Get("slug"), "prefix": r.PostForm.Get("prefix"), "workflow": r.PostForm.Get("workflow"), "kind": r.PostForm.Get("kind")}
	if s.Prov == nil {
		s.showNew(w, r, u, 503, "Provisioning is not available on this instance (no broker): a project made now would have no memory.", v)
		return
	}
	if _, err := s.Prov.Create(r.Context(), provision.New{Slug: v["slug"], Prefix: v["prefix"], Workflow: v["workflow"], Kind: v["kind"]}, u.ID); err != nil {
		s.showNew(w, r, u, 422, err.Error(), v)
		return
	}
	http.Redirect(w, r, "/projects/"+strings.TrimSpace(v["slug"]), http.StatusSeeOther)
}

type step = store.ProvisionStep

func (s *S) page(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showProject(w, r, u, 200, r.PathValue("slug"), nil)
}

// showProject renders the project page; extra carries a refusal of the secrets forms, shown where the owner typed.
func (s *S) showProject(w http.ResponseWriter, r *http.Request, u *core.User, status int, slug string, extra map[string]any) {
	ctx := r.Context()
	h, err := store.ProjectHeadOf(ctx, s.DB, slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	var steps, purge []step
	all, _ := store.ProvisionSteps(ctx, s.DB, h.ID)
	have := map[string]bool{}
	for _, x := range all {
		if strings.HasPrefix(x.Name, "purge_") { // a delete that stopped part way: shown in Archive or delete
			x.Name = strings.TrimPrefix(x.Name, "purge_")
			purge = append(purge, x)
			continue
		}
		steps = append(steps, x)
		have[x.Name] = true
	}
	for _, n := range store.ProjectSteps(ctx, s.DB) { // a step that has not run yet is a step to run (the memory step only where memory is connected)
		if !have[n] {
			steps = append(steps, step{Name: n, Status: "pending", Detail: "has not run yet"})
		}
	}
	incomplete := false
	for _, x := range steps {
		if x.Status != "ok" {
			incomplete = true
		}
	}
	agents, _ := wfbind.OfProject(ctx, s.DB, slug)
	lacks, lacksErr := []provision.Fix(nil), error(nil)
	if s.Prov != nil && !h.Archived {
		lacks, lacksErr = s.Prov.ProjectLacks(ctx, slug)
	}
	if incomplete { // Retry makes the tokens too: its button is the one to name
		lacks = slices.DeleteFunc(lacks, func(l provision.Fix) bool { return l.Button })
	}
	lacking := lacksErr != nil
	for _, l := range lacks {
		lacking = lacking || l.Button
	}
	gaps := s.gapsFor(ctx, slug) // a project whose memory or vault folder is not made is in it (envsvc ProjectFixes): not ready, whatever the workflow says
	data := map[string]any{"Gaps": gaps, "Primary": primaryOf(slug, gaps), "Agents": agents, "Slug": slug, "Prefix": h.Prefix, "Kind": h.Kind, "Workflow": h.Workflow, "WorkflowFrom": h.From, "TemplateNewer": h.Newer, "Steps": steps, "Incomplete": incomplete, "Lacks": lacks, "Lacking": lacking,
		"Retried": r.URL.Query().Get("retried"), "Available": s.Prov != nil, "HasTargets": s.Targets != nil,
		"Archived": h.Archived, "OffReady": !h.Active && !h.Archived && h.Kind != "system" && len(gaps) == 0, "System": h.Kind == "system", "Life": r.URL.Query().Get("life"), "Purge": purge, "Repo": h.Repo}
	if u.CanDecide() { // the secrets are the owner's: a member sees no names
		sd := s.secretsData(ctx, slug)
		for k, v := range sd {
			data[k] = v
		}
	}
	if s.Runs != nil && h.Kind != "system" && !h.Archived {
		box, err := s.runBox(ctx, h.ID, slug)
		if err != nil {
			log.Printf("projects: the run of %s: %v", slug, err)
		} else {
			data["Run"] = box
		}
	}
	for k, v := range extra {
		data[k] = v
	}
	s.show(w, r, u, status, slug, []core.Crumb{{Label: slug}}, "project", data)
}

// switchOn is the overview's Switch on: the project's Active box, pressed where the owner sees that the project is off. Refused while anything is missing (the overview's own list, gapsFor), so a
// project that cannot run its workflow is not turned on; the Settings page holds the same rule in its own words.
func (s *S) switchOn(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() || !core.SameOrigin(r) {
		http.Error(w, "Only the owner can switch a project on, from this site.", http.StatusForbidden)
		return
	}
	slug := r.PathValue("slug")
	h, err := store.ProjectHeadOf(r.Context(), s.DB, slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if h.Archived || h.Kind == "system" {
		s.showProject(w, r, u, http.StatusConflict, slug, map[string]any{"LifeRefusal": "An archived project, and AO itself, cannot be switched on."})
		return
	}
	if gaps := s.gapsFor(r.Context(), slug); len(gaps) > 0 {
		s.showProject(w, r, u, http.StatusUnprocessableEntity, slug, map[string]any{"SwitchRefusal": "Not switched on: " + gaps[0].Text})
		return
	}
	if err := store.SwitchOn(r.Context(), s.DB, h.ID, slug, u.ID, "its overview"); err != nil {
		http.Error(w, "The database did not answer; nothing was changed.", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, "/projects/"+slug, http.StatusSeeOther)
}

func (s *S) retry(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() || !core.SameOrigin(r) || s.Prov == nil {
		http.Error(w, "Only the owner can retry, from this site, on an instance with a broker.", http.StatusForbidden)
		return
	}
	slug := r.PathValue("slug")
	// The creation steps are run only where one is not done: running them records them anew, and a failed one stops every run of the project (pkg/ready projectComplete).
	var id int64
	if err := s.DB.QueryRow(r.Context(), `SELECT id FROM ao.projects WHERE slug=$1`, slug).Scan(&id); err != nil {
		http.NotFound(w, r)
		return
	}
	incomplete, err := store.ProjectIncomplete(r.Context(), s.DB, id)
	if err != nil {
		http.Error(w, "database is not answering", http.StatusServiceUnavailable)
		return
	}
	var failed []string
	if incomplete {
		failed = s.Prov.Project(r.Context(), slug)
	}
	err = s.Prov.Complete(r.Context()) // the notebooks and tokens its agents lack
	n := "done"
	if len(failed) > 0 || err != nil {
		n = "failed"
	}
	http.Redirect(w, r, "/projects/"+slug+"?retried="+n, http.StatusSeeOther)
}

// lifecycle is the project page's Archive, Unarchive and Delete (owner only, from this site): provision.Archive, Unarchive and Delete, the same functions `ao project delete` calls.
// A refusal is shown on the page in the function's words; a delete lands on the projects list, which says what went.
func (s *S) lifecycle(what string) func(http.ResponseWriter, *http.Request, *core.User) {
	return func(w http.ResponseWriter, r *http.Request, u *core.User) {
		if !u.CanDecide() || !core.SameOrigin(r) {
			http.Error(w, "Only the owner can archive or delete a project, from this site.", http.StatusForbidden)
			return
		}
		slug := r.PathValue("slug")
		var err error
		switch what {
		case "archive":
			err = provision.Archive(r.Context(), s.DB, slug, u.ID)
		case "unarchive":
			if err = provision.Unarchive(r.Context(), s.DB, slug, u.ID); err == nil && s.Prov != nil {
				s.Prov.AfterSave(r.Context()) // agents made while it was archived
			}
		case "delete":
			r.ParseForm()
			var gone provision.Purged
			if gone, err = provision.Delete(r.Context(), s.DB, s.Purge, s.Git, slug, strings.TrimSpace(r.PostForm.Get("confirm")), u.ID); err == nil {
				q := url.Values{"deleted": {slug}}
				if gone.Repo != "" {
					q.Set("repo", gone.Repo)
				}
				if strings.HasPrefix(gone.Git, "moved") {
					q.Set("git", "1")
				}
				http.Redirect(w, r, "/projects?"+q.Encode(), http.StatusSeeOther)
				return
			}
		}
		if err != nil {
			if exists, _ := store.ProjectExists(r.Context(), s.DB, slug); !exists {
				http.NotFound(w, r)
				return
			}
			s.showProject(w, r, u, http.StatusConflict, slug, map[string]any{"LifeRefusal": err.Error()})
			return
		}
		http.Redirect(w, r, "/projects/"+slug+"?life="+what+"d#lifecycle", http.StatusSeeOther)
	}
}
