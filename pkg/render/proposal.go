package render

// The proposal step (graph ProposalGate): what its brief says, read from the run's workflow version.

import (
	"context"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
)

// gradeText is what ready.md and every delta say about grading: the grade line when the matrix gives the right (Grades), unless the broker would hold the grades now (evidence.AwaitsChange, the same
// rule it refuses by: the workflow expects a change and the card's branch shows none), then the verdict only. "" without the right.
func (r *Renderer) gradeText(ctx context.Context, x *run) (string, error) {
	grant, _, _, _ := grantOf(x.GrantRaw)
	if !grant.Perms.Grades() {
		return "", nil
	}
	g, err := r.graphOf(ctx, x)
	if err != nil {
		return "", err
	}
	awaits, err := r.awaits(ctx, x, g)
	switch {
	case err != nil:
		return "", err
	case awaits:
		return "Grades come once a change exists: at this step send your verdict and no criteria.\n\n", nil
	}
	return contract.GradeLine + "\n\n", nil
}

// awaits: the run's card has no change to grade yet (evidence.AwaitsChange); false for a run with no workflow step.
func (r *Renderer) awaits(ctx context.Context, x *run, g *graph.Graph) (bool, error) {
	if g == nil {
		return false, nil
	}
	return evidence.AwaitsChange(ctx, r.Pool, g, x.CardID)
}

// graphOf: the run's workflow version graph; nil for a run with no workflow step.
func (r *Renderer) graphOf(ctx context.Context, x *run) (*graph.Graph, error) {
	if x.WFV == nil || x.Node == "" {
		return nil, nil
	}
	var raw []byte
	if err := r.Pool.QueryRow(ctx, `SELECT graph FROM ao.workflow_versions WHERE id=$1`, *x.WFV).Scan(&raw); err != nil {
		return nil, err
	}
	return graph.Parse(raw)
}

// gradeClause: the part of the proposal brief that follows the grade rule (evidence.AwaitsChange), not the proposal: criteria are held back only while no change is on the branch.
func gradeClause(awaits bool) string {
	if !awaits {
		return ""
	}
	return " Grade no criteria here: they are graded once a change exists."
}

// proposalText is what the step that makes or judges a PROPOSAL is told (graph ProposalGate): the card's branch has no change yet by design, the change is made at the step after the approval. The
// reviewer judges the proposal and grades nothing (the broker holds the grades until a change exists), the engineer writes the proposal and makes none (real run 4: the reviewer sent the proposal back for a
// change that was never due, and the engineer's read-only runs were told to make it). It is in every delta, as the rest of stepRules.
func proposalText(g *graph.Graph, node string, awaits bool) string {
	approver, ok := g.ProposalGate(node)
	switch {
	case !ok:
		return ""
	case approver:
		return "This step judges a proposal, not a change: the engineer makes the change at the next step, after you approve, so the card's branch has no change yet, by design. Judge the proposal on the card (is it right, safe and complete for the scope and the criteria; does it name what it checks and how to undo it). Never send back, fail or escalate because no change exists." + gradeClause(awaits) + "\n\n"
	}
	return "This step is the proposal: you write the proposal and make no change. /work is read-only here by design, and the change is made at the next step, after the reviewer approves the proposal. Do not answer could_not_finish because you cannot write; write the proposal as a report on the card.\n\n"
}
