package engine

import (
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/runlimit"
)

// PAR-231 A5 and A6: the limit counters add words and a link; whether a run is retried or blocked, and how it ends, is what the exit code and podman's mark say, as before.
func TestALimitChangesNoRetryAndIsNamedOnlyForABadEnding(t *testing.T) {
	one := int64(1)
	all := &contract.LimitCounts{PidsMax: &one, OOM: &one, OOMKill: &one}
	now := time.Now()
	started := now.Add(-time.Minute)
	for _, c := range []struct {
		code  int
		oom   bool
		named bool
	}{{0, false, false}, {2, false, false}, {10, false, false}, {11, false, false}, {12, false, false}, {13, false, true}, {15, false, false},
		{137, false, true}, {137, true, true}, {143, false, true}, {254, false, true}} {
		s := seen{run: &liveRun{Name: "c", Provider: "p", StartedAt: &started}, now: now, grace: time.Second, node: "Build", slug: "demo",
			st: contract.ContainerState{Exists: true, Status: "exited", ExitCode: c.code, OOMKilled: c.oom}}
		before := classify(s)
		s.st.Limits, s.st.LastCall = all, "Bash {}"
		after := classify(s)
		if before.then != after.then || before.why != after.why || before.tag != after.tag || (before.end == nil) != (after.end == nil) || before.end != nil && *before.end != *after.end {
			t.Errorf("exit %d: the counters changed the outcome: %+v, %+v", c.code, before, after)
		}
		if (after.limit != nil) != c.named {
			t.Errorf("exit %d oom %v: limit %+v, want named %v", c.code, c.oom, after.limit, c.named)
		}
		if after.limit != nil && (after.fix == nil || after.fix.Href != runlimit.Href("demo")) {
			t.Errorf("exit %d: no link to the limits: %+v", c.code, after.fix)
		}
		if s.st.Limits = nil; !c.oom && classify(s).limit != nil {
			t.Errorf("exit %d with no counter file names a limit", c.code)
		}
	}
	// a refused submit has a cause and a page of its own
	s := seen{run: &liveRun{Name: "c", Provider: "p", StartedAt: &started}, now: now, slug: "demo", refusal: &ready.Problem{Text: "refused", Fix: &ready.Fix{Href: "/x", Label: "X"}},
		st: contract.ContainerState{Exists: true, Status: "exited", ExitCode: 13, Limits: all}}
	if o := classify(s); o.limit != nil || o.fix.Href != "/x" {
		t.Errorf("a refused submit: %+v %+v", o.limit, o.fix)
	}
}
