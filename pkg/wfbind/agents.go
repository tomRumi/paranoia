package wfbind

import (
	"context"

	"agent_orchestrator/pkg/graph"
)

// AgentSteps is an agent a workflow runs and the steps it runs them in, by name: what a project made from the workflow brings.
type AgentSteps struct {
	Agent string
	Steps []string
}

// AgentsOf are the agents of the agent steps of g, each once in the order of its first step, with its steps' names (a step with no name is "a step").
func AgentsOf(g *graph.Graph) []AgentSteps {
	var out []AgentSteps
	at := map[string]int{}
	for _, n := range g.Nodes {
		if n.Type != graph.Agent || n.Cfg.Agent == "" {
			continue
		}
		name := n.Cfg.Name
		if name == "" {
			name = "a step"
		}
		i, ok := at[n.Cfg.Agent]
		if !ok {
			i = len(out)
			at[n.Cfg.Agent] = i
			out = append(out, AgentSteps{Agent: n.Cfg.Agent})
		}
		out[i].Steps = append(out[i].Steps, name)
	}
	return out
}

// OfWorkflow are the agents of the current version of the workflow with this slug (nil: it has no saved version).
func OfWorkflow(ctx context.Context, q Querier, slug string) ([]AgentSteps, error) {
	g, err := Current(ctx, q, slug)
	if err != nil || g == nil {
		return nil, err
	}
	return AgentsOf(g), nil
}

// OfProject are the agents of the workflow the project runs.
func OfProject(ctx context.Context, q Querier, project string) ([]AgentSteps, error) {
	var wf string
	if err := q.QueryRow(ctx, `SELECT w.slug FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id WHERE p.slug=$1`, project).Scan(&wf); err != nil {
		return nil, err
	}
	return OfWorkflow(ctx, q, wf)
}
