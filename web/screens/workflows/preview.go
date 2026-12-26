package workflows

// The board preview tab: the board this workflow makes, drawn from the same graph.Stages() the board reads (web/screens/work/board.go), with the gate of each column from the same
// graph.StageGate and the agent steps of each column from graph.StageSteps. No graph logic of its own: a template and a project's own copy both open it.

import (
	"net/http"

	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/web/core"
)

type previewStep struct {
	ID, Agent, Mode, Name string
	PerCard               bool
}

type previewCol struct {
	Key, Name, Kind, Gate, GateTitle string
	Steps                            []previewStep
}

func (w *W) board(rw http.ResponseWriter, r *http.Request, u *core.User) {
	x, err := w.Svc.Workflow(r.Context(), r.PathValue("slug"))
	if err != nil {
		code, text := codeOf(err)
		http.Error(rw, text, code)
		return
	}
	if x.G == nil {
		http.Error(rw, "This workflow has no saved version yet.", http.StatusConflict)
		return
	}
	var cols []previewCol
	for _, s := range x.G.Stages() {
		c := previewCol{Key: s.Key, Name: s.Name, Kind: s.Kind}
		c.Gate, c.GateTitle = x.G.StageGate(s)
		for _, n := range x.G.StageSteps(s) {
			c.Steps = append(c.Steps, previewStep{ID: n.ID, Agent: n.Cfg.Agent, Mode: n.Cfg.Mode, Name: n.Cfg.Name, PerCard: n.Cfg.Runs == graph.PerCard})
		}
		cols = append(cols, c)
	}
	w.page(rw, r, u, 200, &x, "board", "wf_board", map[string]any{"Cols": cols})
}
