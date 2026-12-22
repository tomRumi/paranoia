package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/graph"
)

// RunVerdicts are the verdict words the graph accepts at a run's step (graph.VerdictsAfter on the workflow version and node the run row records). Nil: the run has no workflow step (a
// brainstorm, an ad-hoc run) or no verdict condition follows it, and the role's own rules apply. It is the one reader of the step's vocabulary for ready.md (pkg/render) and submit_result (pkg/broker).
func RunVerdicts(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, runID int64) ([]string, error) {
	var raw []byte
	var node string
	err := q.QueryRow(ctx, `SELECT w.graph, r.node_id FROM ao.runs r JOIN ao.workflow_versions w ON w.id=r.workflow_version_id WHERE r.id=$1 AND r.node_id IS NOT NULL`, runID).Scan(&raw, &node)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	g, err := graph.Parse(raw)
	if err != nil {
		return nil, err
	}
	return g.VerdictsAfter(node), nil
}
