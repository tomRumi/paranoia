package store

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/graph"
)

// PlacesStep says whether the run is a workflow step at a node whose agent names the places the card will change (PAR-298: graph.PlacesSteps, in the workflow with every step). The one
// rule for ready.md (pkg/render) and submit_result (pkg/broker); each asks them only where the project keeps its work in git.
func PlacesStep(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, runID int64) (bool, error) {
	var raw []byte
	var node string
	err := q.QueryRow(ctx, `SELECT w.graph, r.node_id FROM ao.runs r JOIN ao.workflow_versions w ON w.id=r.workflow_version_id
		WHERE r.id=$1 AND r.node_id IS NOT NULL AND r.kind='step'`, runID).Scan(&raw, &node)
	if err == pgx.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	g, err := graph.Parse(raw)
	if err != nil {
		return false, err
	}
	return slices.Contains(g.PlacesSteps(), node), nil
}
