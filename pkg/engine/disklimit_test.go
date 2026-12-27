package engine

import (
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/runlimit"
)

// PAR-30: a run that has a disk reason and still runs is ended by the engine's own limits.
func TestTheHorizonStillStopsARunTheGuardDidNot(t *testing.T) {
	live := contract.ContainerState{Exists: true, Status: "running"}
	plain := classify(seen{run: &liveRun{}, st: live, hung: "past the horizon", hungTag: "OWNER"})
	o := classify(seen{run: &liveRun{}, st: live, hung: "past the horizon", hungTag: "OWNER", disk: &runlimit.Hit{Disk: true}})
	t.Logf("without a disk reason: %v; with one: %v (thenPoll is %v)", plain.then, o.then, thenPoll)
	if o.then == thenPoll {
		t.Fatal("a live run with a disk reason is only waited for: neither the horizon nor the no-progress rule stops it")
	}
}
