package launcher

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"agent_orchestrator/pkg/boximages"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/ready"
)

// The review of PR #48: the skills take-back runs in the git helper's image and nothing checked it. When the skills of a run say the image is missing (skills.Store.Clone of a
// skill_write run), the run is not prepared: the card Blocks with the same words and link as for the git helper.
func TestASkillsCloneWithoutItsImageBlocksWithTheLink(t *testing.T) {
	w := &Walls{Skills: func(context.Context, contract.WakeSpec) (SkillMounts, error) {
		return SkillMounts{}, fmt.Errorf("wrapped: %w", &boximages.MissingError{Ref: "localhost/ao-tools-build:1", Why: "the skills take-back needs it"})
	}}
	err := w.placeSkills(context.Background(), contract.WakeSpec{Name: "ao-x"}, nil, 0)
	var pe *ready.ProblemError
	if !errors.As(err, &pe) || pe.Problem.Code != "image_missing" || pe.Problem.Class != ready.Configuration || !strings.Contains(pe.Problem.Text, "localhost/ao-tools-build:1") {
		t.Fatalf("a skills clone without its image is a configuration finding naming it: %v", err)
	}
	if !strings.Contains(pe.Problem.Text, "is not built on this machine (the skills take-back needs it), so no card") {
		t.Fatalf("the reason says what needs the image: %q", pe.Problem.Text)
	}
	wantFix(t, pe.Problem, "/health#box-images")
}
