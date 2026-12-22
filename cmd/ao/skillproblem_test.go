package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/ready"
)

// Journey 4, step 4.4b/4.5: a skill that no source has (the agent's Config or the environment names it) is a configuration problem the owner fixes: the run is not started, the card is
// Blocked INFRA in the words of the refusal with what to do, and not "gave up after 3 attempts ... prepare: skills: ...". What this box cannot read now stays an ordinary error.
func TestAMissingSkillIsAConfigurationProblemInWords(t *testing.T) {
	refusal := contract.Refuse(422, "The skill no-such-source/no-such-skill cannot be given: it names the skill source no-such-source, which does not exist.")
	err := skillProblem(refusal)
	var pe *ready.ProblemError
	if !errors.As(err, &pe) || pe.Problem.Class != ready.Configuration {
		t.Fatalf("not a configuration problem: %v", err)
	}
	if !strings.Contains(pe.Problem.Text, "no-such-source/no-such-skill") || !strings.Contains(pe.Problem.Text, "Re-run") || strings.Contains(pe.Problem.Text, "prepare:") {
		t.Errorf("the words: %q", pe.Problem.Text)
	}
	other := fmt.Errorf("the skills of source local at abc cannot be read: disk")
	if err := skillProblem(other); err != other {
		t.Errorf("an error that is not a refusal changed: %v", err)
	}
	if skillProblem(nil) != nil {
		t.Errorf("nil is not nil")
	}
}
