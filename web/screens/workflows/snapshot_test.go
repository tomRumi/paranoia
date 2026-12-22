package workflows

import (
	"encoding/json"
	"html/template"
	"os"
	"path/filepath"
	"strings"
	"testing"

	wfdom "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/web/core"
)

// The canvas page drawn without a database, for a person to look at (WF_SNAPSHOT=<dir>: writes <dir>/<graph>.html next to copies of the static files). Skipped otherwise.
func TestCanvasSnapshot(t *testing.T) {
	dir := os.Getenv("WF_SNAPSHOT")
	if dir == "" {
		t.Skip("WF_SNAPSHOT not set")
	}
	w := &W{tpl: template.Must(template.New("").Funcs(core.Funcs()).ParseFS(tplFS, "templates/*.html"))}
	for _, name := range []string{"software-full", "skeleton", "recurring-ops"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "seed", "graphs", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		g, _ := graph.Parse(raw)
		icons := map[string]string{}
		for _, p := range paletteTypes {
			icons[p.Icon] = string(core.IconPath(p.Icon))
		}
		for _, i := range []string{"flow", "trash", "plus", "x"} {
			icons[i] = string(core.IconPath(i))
		}
		f := graph.Check(g, graph.Catalog{Agents: map[string]bool{"architect": true, "engineer": true, "reviewer": true, "tester": true, "itsec": true, "deputy-owner": true}})
		if name == "skeleton" {
			f = append(f, graph.Finding{Node: "n4", Text: "n4: a sample finding drawn on its node"})
		}
		m := meta{Agents: []string{"architect", "engineer", "itsec", "reviewer", "tester"}, Roles: []string{"owner", "engineer", "tester"}, Servers: []string{"target", "playwright"},
			EvidenceKinds: graph.EvidenceKinds(), Icons: icons, Findings: nz(f)}
		gj, _ := json.Marshal(g)
		mj, _ := json.Marshal(m)
		x := &wf{Slug: name, Name: name, Version: 3}
		data := map[string]any{"W": x, "Tab": "canvas", "Used": []string{"demo"}, "Versions": 3, "CanEdit": true, "Graph": template.JS(gj), "Meta": template.JS(mj), "Palette": paletteTypes}
		page := `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="app.css"><link rel="stylesheet" href="workflows.css"></head><body><div id="app"><main class="panel"><header class="ph"><div class="crumbs">Workflows</div><div class="ph-a">` +
			string(w.render("wf_actions", data)) + `</div></header><div class="view" id="view">` + string(w.render("wf_canvas", data)) + `</div></main></div></body></html>`
		page = strings.ReplaceAll(page, `/static/canvas`, `canvas`)
		os.WriteFile(filepath.Join(dir, name+".html"), []byte(page), 0o644)
	}
	for _, f := range []string{"app.css", "canvas.js", "canvas-inspector.js"} {
		b, _ := os.ReadFile(filepath.Join("..", "..", "static", f))
		os.WriteFile(filepath.Join(dir, f), b, 0o644)
	}
	os.WriteFile(filepath.Join(dir, "workflows.css"), css, 0o644)
}

// New workflow starts from the empty graph: it must pass every rule, or the first save of every new workflow is refused.
func TestTheEmptyGraphPassesTheRules(t *testing.T) {
	g, err := graph.Parse([]byte(wfdom.EmptyGraph))
	if err != nil {
		t.Fatal(err)
	}
	if f := graph.Check(g, graph.Catalog{Agents: map[string]bool{}}); len(f) > 0 {
		t.Fatalf("the empty graph breaks the rules: %v", f)
	}
}
