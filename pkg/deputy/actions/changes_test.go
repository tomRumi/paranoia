package actions_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"agent_orchestrator/pkg/deputy/actions"
	dwf "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
)

const (
	nowNodes = `{"id":"n1","type":"trigger","x":0,"y":0},{"id":"n2","type":"agent","x":1,"y":0,"cfg":{"name":"Build","agent":"engineer"}}`
	nowEdge  = `{"from":"n1","to":"n2","kind":"next"}`
	added    = `,{"id":"n3","type":"gate","x":2,"y":0,"cfg":{"name":"Look","approver":"owner"}}`
	addEdge  = `,{"from":"n2","to":"n3","kind":"next"}`
)

func graphOf(nodes, edges string) string {
	return `{"schema":1,"implicit":{"backlog":{"key":"backlog","name":"Backlog"},"blocked":{"key":"blocked","name":"Blocked"}},"nodes":[` + nodes + `],"edges":[` + edges + `]}`
}

// real is the workflow service with graphs: "w" is in force at 99, template "t" at 2, and version 1 of "w" is the one with the added step.
type real struct{ wf }

func (f real) Workflow(_ context.Context, slug string) (dwf.Workflow, error) {
	body, id := graphOf(nowNodes, nowEdge), int64(99)
	if slug == "t" {
		body, id = graphOf(nowNodes+added, nowEdge+addEdge), 2
	}
	g, err := graph.Parse([]byte(body))
	return dwf.Workflow{Slug: slug, G: g, VersionID: id}, err
}

func (f real) VersionGraph(context.Context, string, int) (*graph.Graph, error) {
	return graph.Parse([]byte(graphOf(nowNodes+added, nowEdge+addEdge)))
}

func TestEveryWorkflowSaveSaysItsChangeInWords(t *testing.T) {
	r := &rec{}
	s, _ := services(r)
	s.Workflows = real{wf{r}}
	g := &actions.Gateway{Actions: actions.Registry(s)}
	stepAdded := []string{`added gate n3 "Look" with approver "owner"`, "added connection n2 to n3 (next)"}
	save := func(graph string) string { return fmt.Sprintf(`{"slug":"w","base":99,"graph":%s}`, graph) }
	for _, c := range []struct {
		name, action, in string
		want             []string
	}{
		{"save", "workflows_save", save(graphOf(nowNodes+added, nowEdge+addEdge)), append([]string{"Workflow w would change:"}, stepAdded...)},
		{"save moves", "workflows_save_moves", `{"slug":"w","base":99,"role":"deputy-owner","ticked":["backlog>blocked"]}`, []string{"Workflow w would change:", "deputy-owner may now move backlog > blocked"}},
		{"restore", "workflows_restore", `{"slug":"w","base":99,"n":1}`, append([]string{"Workflow w would change:"}, stepAdded...)},
		{"update from template", "workflows_update_from_template", `{"project":"p","pick":"t","base":99,"template_base":2}`, append([]string{"Workflow project-p would change:"}, stepAdded...)},
		{"a line redrawn only", "workflows_save", save(graphOf(nowNodes, `{"from":"n1","to":"n2","kind":"next","route":[[1,2]]}`)), []string{"Workflow w would change:", "redrawn connection n1 to n2 (next): only its line on the canvas changed"}},
		{"a doubled connection", "workflows_save", save(graphOf(nowNodes, nowEdge+","+nowEdge)), []string{"Workflow w would change:", "added connection n1 to n2 (next) (it is there 2 times now)"}},
		{"no change", "workflows_save", save(graphOf(nowNodes, nowEdge)), []string{"Workflow w stays as it is: the graph is the same as the one in force."}},
		{"made over an older version", "workflows_save", `{"slug":"w","base":98,"graph":{"schema":1}}`,
			[]string{"The workflow was saved again since this was proposed: Do it will be refused (not saved: workflow w is at base 99, not 98. Read it again (workflows_get) and save over that.)"}},
		{"an older template", "workflows_update_from_template", `{"project":"p","pick":"t","base":99,"template_base":1}`,
			[]string{"The workflow was saved again since this was proposed: Do it will be refused (not updated: the template t is at base 2, not 1.)"}},
		{"not a graph", "workflows_save", `{"slug":"w","base":99,"graph":{"schema":7}}`, []string{"Do it will be refused: this save names no graph that can be written over workflow w."}},
		{"not a save", "workflows_new", `{"slug":"n","name":"N"}`, nil},
	} {
		got, err := g.Changes(context.Background(), c.action, json.RawMessage(c.in))
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v\n got %q\nwant %q", c.name, err, got, c.want)
		}
	}
}
