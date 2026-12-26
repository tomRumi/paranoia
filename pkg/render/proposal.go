package render

// The proposal step (graph ProposalGate): what its brief says, read from the run's workflow version.

import (
	"context"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/evidence"
	"agent_orchestrator/pkg/graph"
)

// gradeText is what ready.md and every delta say about grading: the grade line when the matrix gives the right (Grades), unless the broker would hold the grades now (evidence.GradesHeld, the same
// rule it refuses by), then the verdict only. "" without the right.
func (r *Renderer) gradeText(ctx context.Context, x *run) (string, error) {
	grant, _, _, _ := grantOf(x.GrantRaw)
	if !grant.Perms.Grades() {
		return "", nil
	}
	g, err := r.graphOf(ctx, x)
	if err != nil || g == nil {
		return contract.GradeLine + "\n\n", err
	}
	held, err := evidence.GradesHeld(ctx, r.Pool, g, x.Node, x.CardID)
	switch {
	case err != nil:
		return "", err
	case held == evidence.HeldProposal:
		return "Grade no criteria on a proposal: at this step send your verdict and no criteria.\n\n", nil
	case held != "":
		return "Grades come once a change exists: at this step send your verdict and no criteria.\n\n", nil
	}
	return contract.GradeLine + "\n\n", nil
}

// graphOf: the graph the run's card runs (its workflow version without the steps left out); nil for a run with no workflow step.
func (r *Renderer) graphOf(ctx context.Context, x *run) (*graph.Graph, error) {
	if x.WFV == nil || x.Node == "" {
		return nil, nil
	}
	var raw, choice []byte
	if err := r.Pool.QueryRow(ctx, `SELECT w.graph, c.step_choice FROM ao.workflow_versions w LEFT JOIN ao.cards c ON c.id=$2 WHERE w.id=$1`, *x.WFV, x.CardID).Scan(&raw, &choice); err != nil {
		return nil, err
	}
	g, err := graph.Parse(raw)
	if err != nil {
		return nil, err
	}
	return g.For(choice)
}

// proposalText is what the step that makes or judges a PROPOSAL is told (graph ProposalGate): the change is made at the step after the approval. The reviewer judges the proposal (gradeText says it grades
// nothing), the engineer writes it and makes no change (real run 4: the reviewer sent the proposal back for a change that was never due, and the engineer's read-only runs were told to make it). It is in
// every delta, as the rest of stepRules.
func proposalText(g *graph.Graph, node string) string {
	approver, ok := g.ProposalGate(node)
	switch {
	case !ok:
		return ""
	case approver:
		return "This step judges a proposal, not a change: the engineer makes the change at the next step, after you approve. Judge the proposal on the card (is it right, safe and complete for the scope and the criteria; does it name what it checks and how to undo it). Never send back or escalate because the proposed change is not made yet.\n\n"
	}
	return "This step is the proposal: you write the proposal and make no change. /work is read-only here by design, and the change is made at the next step, after the reviewer approves the proposal. Do not answer could_not_finish because you cannot write; write the proposal as a report on the card.\n\n"
}
