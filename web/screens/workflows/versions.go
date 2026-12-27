package workflows

// Versions: the list, and what changed between two of them in words (graph.Diff). Restore and Duplicate are in create.go.

import (
	"net/http"
	"strconv"

	wfdom "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/web/core"
)

func itoa(i int) string { return strconv.Itoa(i) }

type verRow struct {
	wfdom.VersionRow
	OnA, OnB bool
}

func (w *W) versions(rw http.ResponseWriter, r *http.Request, u *core.User) {
	w.showVersions(rw, r, u, 200, "", nil)
}

// showVersions draws the list, the diff of a to b (?a=&b=), Restore for b when it is not the current one, and Duplicate; after a refused Restore or Duplicate it shows the
// refusal with its findings.
func (w *W) showVersions(rw http.ResponseWriter, r *http.Request, u *core.User, status int, text string, f []graph.Finding) {
	x, err := w.Svc.Workflow(r.Context(), r.PathValue("slug"))
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	rows, _ := w.Svc.Versions(r.Context(), &x)
	var vs []verRow
	for _, v := range rows {
		vs = append(vs, verRow{VersionRow: v})
	}
	pick := func(k string, def int) int {
		if n, err := strconv.Atoi(r.FormValue(k)); err == nil {
			return n
		}
		return def
	}
	b := pick("b", pick("version", x.Version))
	a := pick("a", b-1)
	var ga, gb *graph.Graph
	for i := range vs {
		vs[i].OnA, vs[i].OnB = vs[i].Version == a, vs[i].Version == b
		if vs[i].OnA {
			ga = vs[i].G
		}
		if vs[i].OnB {
			gb = vs[i].G
		}
	}
	var lines []string
	if ga != nil && gb != nil {
		lines = graph.Diff(ga, gb)
	}
	w.page(rw, r, u, status, &x, "versions", "wf_versions", map[string]any{"Rows": vs, "A": a, "B": b, "Lines": lines, "Compared": ga != nil && gb != nil,
		"Restore": gb != nil && b != x.Version, "Refusal": text, "Findings": f})
}
