package workflows

// A project's own workflow (design fn-projenv 11). /projects/{slug}/workflow opens it in the designer (its canvas, moves and versions; a save checks that one project only).
// Update from template replaces its graph with a template's current version: the page shows what changes and names the project's own edits that the replace loses (Q-W1),
// and the template may be another one than it came from (Q-W2, what binding to another workflow was). The save is an ordinary new version (the service's stale guard,
// Validate, Bind and the board rule for the project, cards outside the new stages refused), recording the template version it came from. Placed cards keep their pins.

import (
	"errors"
	"net/http"
	"strconv"

	"agent_orchestrator/pkg/contract"
	wfdom "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/web/core"
)

// projectWorkflow opens the project's workflow in the designer.
func (w *W) projectWorkflow(rw http.ResponseWriter, r *http.Request, u *core.User) {
	s, err := w.Svc.ProjectWorkflow(r.Context(), r.PathValue("slug"))
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	http.Redirect(rw, r, "/workflows/"+s, http.StatusSeeOther)
}

type tplOpt struct {
	Slug, Name string
	Version    int
	On         bool
}

func (w *W) updatePage(rw http.ResponseWriter, r *http.Request, u *core.User) {
	w.showUpdate(rw, r, u, 200, "", nil)
}

// showUpdate is the confirm screen: the template picked (default: the one the workflow came from), the changes the replace makes, and the project's own edits it loses.
func (w *W) showUpdate(rw http.ResponseWriter, r *http.Request, u *core.User, status int, text string, f []graph.Finding) {
	project := r.PathValue("slug")
	v, err := w.Svc.UpdateView(r.Context(), project, r.FormValue("template"))
	if errors.Is(err, wfdom.ErrNoProject) {
		http.NotFound(rw, r)
		return
	} else if err != nil {
		code, text := codeOf(err)
		http.Error(rw, text, code)
		return
	}
	var opts []tplOpt
	for _, t := range v.Templates {
		opts = append(opts, tplOpt{Slug: t.Slug, Name: t.Name, Version: t.Version, On: t.Slug == v.Pick})
	}
	data := map[string]any{"Project": project, "W": &v.W, "Templates": opts, "Refusal": text, "Findings": f, "CanEdit": u.CanDecide()}
	if v.T != nil {
		data["T"] = v.T
		if v.W.G != nil && v.T.G != nil {
			data["Lines"] = graph.Diff(v.W.G, v.T.G)
		}
		if v.Copied != nil && v.W.G != nil {
			data["Lost"] = graph.Diff(v.Copied, v.W.G) // what the project changed since its copy: the replace overwrites it
		}
	}
	w.Core.Render(rw, r, u, status, core.Page{Title: project + ": update from template", Crumbs: []core.Crumb{{Label: "Projects", Href: "/projects"}, {Label: project, Href: "/projects/" + project}, {Label: "Workflow", Href: "/workflows/" + v.Slug}, {Label: "Update from template"}},
		Body: w.render("wf_update", data)})
}

// updateSave replaces the project's workflow with the template's current version, as a new version of the project's workflow. base is the project version the screen showed
// and tbase the template version it showed: either saved meanwhile refuses (the owner confirmed a diff that is no longer the one that would be applied).
func (w *W) updateSave(rw http.ResponseWriter, r *http.Request, u *core.User) {
	r.ParseForm()
	project, pick := r.PathValue("slug"), r.PostForm.Get("template")
	base, _ := strconv.ParseInt(r.PostForm.Get("base"), 10, 64)
	tbase, _ := strconv.ParseInt(r.PostForm.Get("tbase"), 10, 64)
	ver, ws, err := w.Svc.UpdateFromTemplate(r.Context(), contract.ActorID(u.ID), project, pick, base, tbase)
	if errors.Is(err, wfdom.ErrNoProject) {
		http.NotFound(rw, r)
		return
	} else if err != nil {
		code, text := codeOf(err)
		w.showUpdate(rw, r, u, code, text, findingsOf(err))
		return
	}
	http.Redirect(rw, r, "/workflows/"+ws+"?saved="+strconv.Itoa(ver), http.StatusSeeOther)
}
