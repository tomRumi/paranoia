package projects

import (
	"net/http"
	"regexp"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

// refRe is a repository as the delete names it (owner/name, maybe "(already gone)"): what the list's banner may repeat from its link.
var refRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+( \(already gone\))?$`)

type listRow struct {
	Slug, Workflow, Binding string
	Active, CanRun          bool
	Open                    int
}

// list is the Projects screen: every project (the owner and members both read it), with whether it runs, whether its workflow binding lets it, and how many cards are open.
// The words are the project page's own (gapsFor: the binding and the plan page's findings), so the list and the page never disagree.
func (s *S) list(w http.ResponseWriter, r *http.Request, u *core.User) {
	ctx := r.Context()
	projs, err := store.ProjectList(ctx, s.DB)
	if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	out := make([]listRow, 0, len(projs))
	for _, p := range projs {
		out = append(out, listRow{Slug: p.Slug, Workflow: p.Workflow, Active: p.Active, Open: p.Open})
	}
	for i := range out {
		out[i].CanRun = len(s.gapsFor(ctx, out[i].Slug)) == 0
		if out[i].CanRun {
			out[i].Binding = "ready to run"
		} else {
			out[i].Binding = "needs setup before it can run"
		}
	}
	archived, _ := store.ArchivedProjects(ctx, s.DB) // archived projects are in no list but this one: the way back to Unarchive or Delete
	data := map[string]any{"Rows": out, "Archived": archived}
	if d := r.URL.Query().Get("deleted"); d != "" { // only a slug that is no project any more, so a crafted link cannot put words on the page
		if exists, err := store.ProjectExists(ctx, s.DB, d); err == nil && !exists && slugRe.MatchString(d) {
			data["Deleted"] = d
			if rp := r.URL.Query().Get("repo"); refRe.MatchString(rp) {
				data["Repo"] = rp
			}
			data["Git"] = r.URL.Query().Get("git") != ""
		}
	}
	s.show(w, r, u, 200, "Projects", []core.Crumb{{Label: "Projects"}}, "list", data)
}
