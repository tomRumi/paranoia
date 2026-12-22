package ready

import (
	"context"
	"errors"
	"testing"

	"agent_orchestrator/pkg/contract"
)

type fakeContainer struct {
	rep   Report
	err   error
	asked int
}

func (f *fakeContainer) Ready(context.Context, contract.WakeSpec) (Report, error) {
	f.asked++
	return f.rep, f.err
}

// The container side's findings come through as they are; "not ready" with no problem named is a configuration problem (a harness that says no and does not say why does not follow the
// contract); an error of the check itself is an error, not a pass.
func TestReadinessPassesTheContainersFindingsOn(t *testing.T) {
	ctx := context.Background()
	c := &fakeContainer{rep: Report{Ready: true, Problems: []Problem{}, Checked: []string{"provider p: 1-token call"}}}
	if rep, err := (Readiness{Container: c}).Ready(ctx, contract.WakeSpec{RunKey: "r"}); err != nil || !rep.Ready || len(rep.Checked) != 1 {
		t.Fatalf("a ready container: %+v %v", rep, err)
	}
	c.rep = Report{}
	c.rep.Add(Problem{Code: "mcp_down", Class: Environment, Text: "down"})
	if rep, _ := (Readiness{Container: c}).Ready(ctx, contract.WakeSpec{}); rep.Ready || len(rep.Problems) != 1 || rep.Worst() != Environment {
		t.Fatalf("an environment problem: %+v", rep)
	}
	c.rep = Report{Ready: false}
	if rep, _ := (Readiness{Container: c}).Ready(ctx, contract.WakeSpec{}); rep.Ready || len(rep.Problems) != 1 || rep.Worst() != Configuration {
		t.Fatalf("not ready and no reason: %+v", rep)
	}
	c.err = errors.New("podman: gone")
	if _, err := (Readiness{Container: c}).Ready(ctx, contract.WakeSpec{}); err == nil {
		t.Fatal("a check that could not be run read as ready")
	}
	if rep, err := (Readiness{}).Ready(ctx, contract.WakeSpec{}); err != nil || !rep.Ready {
		t.Fatalf("nothing to check: %+v %v", rep, err)
	}
}
