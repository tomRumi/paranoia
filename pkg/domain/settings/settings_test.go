package settings

import (
	"errors"
	"math"
	"testing"

	"agent_orchestrator/pkg/contract"
)

func TestBuildLimitsCheck(t *testing.T) {
	ok := BuildLimits{Minutes: 30, Memory: "4g", CPUs: 2, Pids: 1024, DiskGiB: 20}
	if err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*BuildLimits){
		"minutes": func(l *BuildLimits) { l.Minutes = 241 }, "memory": func(l *BuildLimits) { l.Memory = "0g" }, "cpus": func(l *BuildLimits) { l.CPUs = 0.1 },
		"cpus NaN": func(l *BuildLimits) { l.CPUs = math.NaN() }, "cpus +Inf": func(l *BuildLimits) { l.CPUs = math.Inf(1) }, "cpus -Inf": func(l *BuildLimits) { l.CPUs = math.Inf(-1) },
		"pids": func(l *BuildLimits) { l.Pids = 63 }, "disk": func(l *BuildLimits) { l.DiskGiB = 0 },
	} {
		l := ok
		mut(&l)
		if l.Check() == nil {
			t.Errorf("%s: a bad limit was accepted", name)
		}
	}
}

func TestNotificationsCheck(t *testing.T) {
	good := Notifications{Topic: "my-topic", URL: "https://ntfy.sh", CIStaleHours: "12", SlowFactor: "3"}
	if err := good.Check(); err != nil {
		t.Fatal(err)
	}
	if err := (Notifications{}).Check(); err != nil {
		t.Fatalf("all empty is the defaults: %v", err)
	}
	for name, n := range map[string]Notifications{
		"topic": {Topic: "a b"}, "http url": {URL: "http://example.com"}, "ci low": {CIStaleHours: "0"}, "ci high": {CIStaleHours: "721"}, "ci word": {CIStaleHours: "x"},
		"slow low": {SlowFactor: "1"}, "slow nan": {SlowFactor: "NaN"}, "slow inf": {SlowFactor: "Inf"},
	} {
		var r contract.Refusal
		if err := n.Check(); !errors.As(err, &r) || r.Code != 400 {
			t.Errorf("%s: want a 400 refusal, got %v", name, err)
		}
	}
}

func TestSameHost(t *testing.T) {
	if !SameHost("Example.com.", "example.com") || SameHost("a.com", "b.com") {
		t.Fatal("hosts compare without case and a trailing dot")
	}
}
