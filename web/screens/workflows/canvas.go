package workflows

// The canvas tab: the page carries the graph as JSON (a data block, not a script: CSP script-src 'self'), canvas.js edits it, and two JSON posts ask the server to validate and to save.

import (
	"encoding/json"
	"html/template"
	"net/http"

	"agent_orchestrator/pkg/contract"
	wfdom "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/web/core"
)

// paletteTypes are the node types the palette offers, in the mockup's order plus the connector.
var paletteTypes = []struct{ Type, Label, Icon string }{
	{graph.Trigger, "Trigger", "trigger"}, {graph.Stage, "Stage", "stage"}, {graph.Agent, "Agent step", "bot"}, {graph.Gate, "Gate", "shield"},
	{graph.Checks, "Checks", "check"},
	{graph.Condition, "Condition", "branch"}, {graph.Connector, "Connector", "plug"}, {graph.Consult, "Consult policy", "consult"}, {graph.Notify, "Notify", "bell"},
}

// meta is what the canvas needs besides the graph: the names it offers, the icon paths, and the findings to draw at once.
type meta struct {
	Agents        []string          `json:"agents"`
	Roles         []string          `json:"roles"`
	Servers       []string          `json:"servers"`
	EvidenceKinds []string          `json:"evidenceKinds"`
	Icons         map[string]string `json:"icons"`
	Findings      []graph.Finding   `json:"findings"`
}

// metaFor is the names the service collects (agents, move roles, server slots) with the icon paths and the evidence kinds, and the findings of the graph's own rules as it opens.
func (w *W) metaFor(r *http.Request, g *graph.Graph) meta {
	m := w.Svc.MetaFor(r.Context(), g)
	icons := map[string]string{}
	for _, p := range paletteTypes {
		icons[p.Icon] = string(core.IconPath(p.Icon))
	}
	for _, i := range []string{"flow", "trash", "plus", "x"} {
		icons[i] = string(core.IconPath(i))
	}
	return meta{Agents: m.Agents, Roles: m.Roles, Servers: m.Servers, EvidenceKinds: graph.EvidenceKinds(), Icons: icons, Findings: nz(m.Findings)}
}

func (w *W) canvas(rw http.ResponseWriter, r *http.Request, u *core.User) {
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
	gj, _ := json.Marshal(x.G)
	m := w.metaFor(r, x.G)
	mj, _ := json.Marshal(m)
	w.page(rw, r, u, 200, &x, "canvas", "wf_canvas", map[string]any{"Graph": template.JS(gj), "Meta": template.JS(mj), "Palette": paletteTypes})
}

// body of the two posts: the graph as the canvas holds it, the version it was loaded on, and a note for the version.
type post struct {
	Graph json.RawMessage `json:"graph"`
	Base  int64           `json:"base"`
	Note  string          `json:"note"`
}

func readPost(rw http.ResponseWriter, r *http.Request) (*graph.Graph, post, error) {
	r.Body = http.MaxBytesReader(rw, r.Body, 2<<20)
	var p post
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		return nil, p, wfdom.Refusal{Text: "The request is not a graph: " + err.Error()}
	}
	g, err := graph.Parse(p.Graph)
	if err != nil {
		return nil, p, wfdom.Refusal{Text: "The graph cannot be read: " + err.Error()}
	}
	return g, p, nil
}

func writeJSON(rw http.ResponseWriter, status int, v any) {
	rw.Header().Set("Content-Type", "application/json")
	rw.Header().Set("Cache-Control", "no-store")
	rw.WriteHeader(status)
	json.NewEncoder(rw).Encode(v)
}

// answer is what the canvas reads back: the findings (placed), the projects checked, the canonical hash, and for a save the new version.
type answer struct {
	Findings []graph.Finding `json:"findings"`
	Bound    []string        `json:"bound"`
	SHA256   string          `json:"sha256,omitempty"`
	Version  int             `json:"version,omitempty"`
	Error    string          `json:"error,omitempty"`
}

func refuseJSON(rw http.ResponseWriter, err error) {
	code, text := codeOf(err)
	writeJSON(rw, code, answer{Error: text, Findings: nz(findingsOf(err))})
}

// validate runs the rules a save runs (Validate with the catalog; for every bound project Bind and the board rule) and writes nothing. It is the owner's: it asks the
// projects' connectors through the broker.
func (w *W) validate(rw http.ResponseWriter, r *http.Request, u *core.User) {
	g, _, err := readPost(rw, r)
	if err != nil {
		refuseJSON(rw, err)
		return
	}
	c, err := w.Svc.Validate(r.Context(), r.PathValue("slug"), g)
	if err != nil {
		refuseJSON(rw, err)
		return
	}
	writeJSON(rw, 200, answer{Findings: nz(c.Findings), Bound: c.Bound, SHA256: c.SHA256})
}

func nz(f []graph.Finding) []graph.Finding {
	if f == nil {
		return []graph.Finding{}
	}
	return f
}

// save writes the graph as the next version of the version it was loaded on, after the same checks; refused, it answers 422 with the findings and nothing is written.
func (w *W) save(rw http.ResponseWriter, r *http.Request, u *core.User) {
	g, p, err := readPost(rw, r)
	if err != nil {
		refuseJSON(rw, err)
		return
	}
	ver, err := w.Svc.Save(r.Context(), contract.ActorID(u.ID), r.PathValue("slug"), p.Base, p.Note, g)
	if err != nil {
		refuseJSON(rw, err)
		return
	}
	writeJSON(rw, 200, answer{Version: ver, Findings: []graph.Finding{}})
}
