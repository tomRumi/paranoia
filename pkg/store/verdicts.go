package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/graph"
)

// RunStep is the workflow graph the run's card runs and the node the run row records; a nil graph: the run has no workflow step (a brainstorm, an ad-hoc run).
func RunStep(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, runID int64) (*graph.Graph, string, error) {
	var raw, choice []byte
	var node string
	err := q.QueryRow(ctx, `SELECT w.graph, r.node_id, c.step_choice FROM ao.runs r JOIN ao.workflow_versions w ON w.id=r.workflow_version_id LEFT JOIN ao.cards c ON c.id=r.card_id WHERE r.id=$1 AND r.node_id IS NOT NULL`, runID).Scan(&raw, &node, &choice)
	if err == pgx.ErrNoRows {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	g, err := graph.Parse(raw)
	if err != nil {
		return nil, node, err
	}
	g, err = g.For(choice)
	return g, node, err
}

// RunVerdicts are the verdict words the graph accepts at a run's step (graph.VerdictsAfter). Nil: no workflow step, or the role's own rules apply. It is the one reader of the step's vocabulary for
// ready.md (pkg/render) and submit_result (pkg/broker).
func RunVerdicts(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, runID int64) ([]string, error) {
	g, node, err := RunStep(ctx, q, runID)
	if err != nil || g == nil {
		return nil, err
	}
	return g.VerdictsAfter(node), nil
}
