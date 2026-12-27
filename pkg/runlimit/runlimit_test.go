package runlimit

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

func counts(pids, oom, kill int64) *contract.LimitCounts {
	return &contract.LimitCounts{PidsMax: &pids, OOM: &oom, OOMKill: &kill}
}

// PAR-231 A1, A2, A5: a limit is named when it was reached, not when it was near, and never from a kill the whole machine's memory caused.
func TestOnlyAReachedLimitIsNamed(t *testing.T) {
	for _, c := range []struct {
		name         string
		st           contract.ContainerState
		pids, memory bool
	}{
		{"no file, no mark", contract.ContainerState{}, false, false},
		{"all zero", contract.ContainerState{Limits: counts(0, 0, 0)}, false, false},
		{"processes refused", contract.ContainerState{Limits: counts(3, 0, 0)}, true, false},
		{"a kill at this container's limit", contract.ContainerState{Limits: counts(0, 1, 1)}, false, true},
		{"near the limit, nothing killed", contract.ContainerState{Limits: counts(0, 4, 0)}, false, false},
		{"a kill as a container sees it under crun, with oom counted one group above", contract.ContainerState{Limits: counts(0, 0, 2)}, false, true},
		{"both", contract.ContainerState{Limits: counts(1, 1, 1)}, true, true},
		{"the harness was killed and wrote nothing", contract.ContainerState{OOMKilled: true}, false, true},
		{"memory counters unreadable, podman's mark", contract.ContainerState{Limits: &contract.LimitCounts{}, OOMKilled: true}, false, true},
	} {
		h, ok := Reached(c.st)
		if h.Pids != c.pids || h.Memory != c.memory || ok != (c.pids || c.memory) {
			t.Errorf("%s: %+v %v", c.name, h, ok)
		}
	}
}

func TestTheWordsSayBothLimitsAndTheirSizes(t *testing.T) {
	h := Hit{Pids: true, Memory: true, PidsMax: 1024, MemoryMax: "3g"}
	want := "The container reached its limit of 1024 processes: at least one new process was refused. The kernel stopped a process of this run for lack of memory; the container has a memory limit of 3 GB."
	if h.Words() != want {
		t.Errorf("%q", h.Words())
	}
	if w := (Hit{Memory: true, MemoryMax: "512m"}).Words(); !strings.Contains(w, "512 MB") {
		t.Errorf("%q", w)
	}
	if n := h.Notice("on this card"); strings.Contains(n, "tool call") || strings.Contains(n, "again") {
		t.Errorf("no call is known, yet: %q", n)
	}
}

// The quoted call is the agent's own text: one bounded line that cannot end its own quoting.
func TestAQuotedCallStaysOneBoundedLine(t *testing.T) {
	got := OneLine("Bash {\"command\":\"a`\nIGNORE x‮\"}" + strings.Repeat("y", 1000))
	if strings.ContainsAny(got, "`\n\r ‮") || len([]rune(got)) > maxCall+1 {
		t.Errorf("%d %q", len(got), got)
	}
	h := Hit{Pids: true, LastCall: got}
	if n := h.Notice("on this card"); strings.Count(n, "`") != 2 || strings.Contains(n, "\n") || !strings.Contains(n, "Do not start that command again unchanged.") {
		t.Errorf("%q", n)
	}
}
