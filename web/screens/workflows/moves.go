package workflows

// Who may move what: one role at a time, a grid of from-stage by to-stage (the graph's moves table, keyed by stage key). A save replaces that role's moves and is a new version
// of the workflow, checked like any save; the rules of the moves table (the WIP stage's approver, no gate skipped by a non-owner: F9) come back on their cells.

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	wfdom "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/web/core"
)

type mvCell struct {
	From, To, Key string
	On, Same      bool
	Bad           string // the findings on this move, in words
}

type mvRow struct {
	From  graph.StageInfo
	Cells []mvCell
}

type mvRole struct {
	Name string
	N    int
	On   bool
}

func (w *W) moves(rw http.ResponseWriter, r *http.Request, u *core.User) {
	w.showMoves(rw, r, u, 200, "", nil, nil)
}

// showMoves draws the grid of one role; after a refused save it shows the ticks that were sent, with the findings on their cells.
func (w *W) showMoves(rw http.ResponseWriter, r *http.Request, u *core.User, status int, text string, f []graph.Finding, sent *graph.Graph) {
	x, err := w.Svc.Workflow(r.Context(), r.PathValue("slug"))
	if err != nil || x.G == nil {
		http.NotFound(rw, r)
		return
	}
	g := x.G
	if sent != nil {
		g = sent
	}
	m := w.metaFor(r, g)
	if f == nil {
		f = m.Findings
	}
	role := r.URL.Query().Get("role")
	if role == "" {
		role = r.PostForm.Get("role")
	}
	if role == "" {
		role = "owner"
	}
	var roles []mvRole
	known := false
	for _, n := range m.Roles {
		roles = append(roles, mvRole{n, len(g.Moves[n]), n == role})
		known = known || n == role
	}
	if !known {
		roles = append(roles, mvRole{role, len(g.Moves[role]), true})
	}
	bad := map[string][]string{}
	var general []string
	for _, x := range f {
		if x.Role == role && x.From != "" {
			bad[x.From+">"+x.To] = append(bad[x.From+">"+x.To], x.Text)
		} else if strings.HasPrefix(x.Text, "moves:") && (x.Role == role || x.Role == "") {
			general = append(general, x.Text)
		}
	}
	stages := g.Stages()
	var rows []mvRow
	for _, a := range stages {
		row := mvRow{From: a}
		for _, b := range stages {
			k := a.Key + ">" + b.Key
			row.Cells = append(row.Cells, mvCell{From: a.Key, To: b.Key, Key: k, Same: a.Key == b.Key, On: g.CanMove(role, a.Key, b.Key), Bad: strings.Join(bad[k], " ")})
		}
		rows = append(rows, row)
	}
	w.page(rw, r, u, status, &x, "moves", "wf_moves", map[string]any{"Role": role, "Roles": roles, "Stages": stages, "Rows": rows, "Refusal": text, "General": general})
}

// movesSave replaces one role's moves with the ticked cells, in the board's order, and saves the graph as the next version of the one the form was drawn on.
func (w *W) movesSave(rw http.ResponseWriter, r *http.Request, u *core.User) {
	r.ParseForm()
	role := strings.TrimSpace(r.PostForm.Get("role"))
	slug := r.PathValue("slug")
	base, _ := strconv.ParseInt(r.PostForm.Get("base"), 10, 64)
	ver, sent, err := w.Svc.SaveMoves(r.Context(), contract.ActorID(u.ID), slug, base, role, r.PostForm["m"])
	if err != nil {
		code, text := codeOf(err)
		var rf wfdom.Refusal
		if errors.As(err, &rf) && rf.Stale {
			sent = nil // the ticks were made on an older version: show what is current, not them
		}
		w.showMoves(rw, r, u, code, text, findingsOf(err), sent)
		return
	}
	http.Redirect(rw, r, "/workflows/"+url.PathEscape(slug)+"/moves?"+url.Values{"role": {role}, "saved": {itoa(ver)}}.Encode(), http.StatusSeeOther)
}
