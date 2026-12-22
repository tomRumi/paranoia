package workflows

// Making versions from versions: New workflow (from nothing, or from a workflow: that is Duplicate), and Restore (an old version saved again as the newest). Each is one call to the
// service (pkg/service/workflows), which holds the checks, the new row and the history row.

import (
	"net/http"
	"net/url"
	"strconv"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/web/core"
)

// newWorkflow is the list's New workflow form (and its rows' Duplicate, which preselects the workflow to start from).
func (w *W) newWorkflow(rw http.ResponseWriter, r *http.Request, u *core.User) {
	r.ParseForm()
	slug, err := w.Svc.New(r.Context(), contract.ActorID(u.ID), r.PostForm.Get("slug"), r.PostForm.Get("name"), r.PostForm.Get("from"))
	if err != nil {
		code, text := codeOf(err)
		w.showList(rw, r, u, code, text, findingsOf(err))
		return
	}
	http.Redirect(rw, r, "/workflows/"+url.PathEscape(slug)+"?saved=1", http.StatusSeeOther)
}

// duplicate is Duplicate on the versions tab: a new workflow whose version 1 is this one's current version.
func (w *W) duplicate(rw http.ResponseWriter, r *http.Request, u *core.User) {
	r.ParseForm()
	slug, err := w.Svc.New(r.Context(), contract.ActorID(u.ID), r.PostForm.Get("slug"), r.PostForm.Get("name"), r.PathValue("slug"))
	if err != nil {
		code, text := codeOf(err)
		w.showVersions(rw, r, u, code, text, findingsOf(err))
		return
	}
	http.Redirect(rw, r, "/workflows/"+url.PathEscape(slug)+"?saved=1", http.StatusSeeOther)
}

// restore saves an old version's graph as the newest version, through the same checks as any save (a rule that holds now may not have held then).
func (w *W) restore(rw http.ResponseWriter, r *http.Request, u *core.User) {
	r.ParseForm()
	slug := r.PathValue("slug")
	n, _ := strconv.Atoi(r.PostForm.Get("version"))
	base, _ := strconv.ParseInt(r.PostForm.Get("base"), 10, 64)
	ver, err := w.Svc.Restore(r.Context(), contract.ActorID(u.ID), slug, base, n)
	if err != nil {
		code, text := codeOf(err)
		w.showVersions(rw, r, u, code, text, findingsOf(err))
		return
	}
	http.Redirect(rw, r, "/workflows/"+url.PathEscape(slug)+"/versions?saved="+strconv.Itoa(ver), http.StatusSeeOther)
}
