package gate

import (
	"testing"

	"agent_orchestrator/pkg/engine/fakes"
)

// Real run 4 (problems 1, 2, 8): a code-only project (evidence kind files, no tool server) must reach Done with no owner edit of the workflow or the instructions. The golden path of this gate and the
// journeys use a fake harness whose reviewer always has a tool server to read and whose engineer always commits, so this was never met: the proposal gate asked the reviewer for a read of a tool server the
// project does not have, and the build gate asked for screenshots of text. Here the reviewer has only what such a project's reviewer has (a command in /work), the engineer's evidence is a diff and a check,
// and the card goes Approve proposal -> Build -> Publish -> Live check -> Done, the owner pressing only the gates that are the owner's (scope, publish).
func TestACodeOnlyProjectReachesDoneWithNoOwnerWorkaround(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	w.X(`UPDATE ao.projects SET evidence='{"kind":"files"}'::jsonb WHERE slug=$1`, Project)
	id := w.NewCard("a code-only card")

	// Approve proposal (n7): the reviewer judged the proposal with its own command on the repository; it has no tool server to read
	w.WalkTo(id, "n7", "running")
	w.GiveEvidence(id, EvStep)
	w.Finish(id, fakes.Exit{Result: PassResult("approve")})
	w.Settle()
	if v := w.View(id); v.Node != "n8" || v.State != "running" {
		t.Fatalf("the proposal of a project with no tool server is approved on the reviewer's own command: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n7' AND chosen='refused_no_evidence'`, id); n != 0 {
		t.Fatalf("%d refusals of the reviewer's approval", n)
	}

	// Build: the engineer commits; the build gate asks a files project for the diff and the reviewer's own check, never for screenshots
	w.WalkTo(id, "n10", "running")
	w.GiveEvidence(id, EvDiff)
	w.GiveEvidence(id, EvArtifact)
	w.Finish(id, fakes.Exit{Result: PassResult("approve")})
	w.Settle()
	if v := w.View(id); v.State == "blocked" || v.Node == "n8" || v.Node == "n10" {
		t.Fatalf("the build gate of a files project must pass on the diff and the reviewer's own check: %s", v)
	}

	// Publish (the owner's gate), Live check, Done
	w.WalkTo(id, "", "done")
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND status='rejected'`, id); n != 0 {
		t.Fatalf("%d rejected decisions on the way to Done", n)
	}
}
