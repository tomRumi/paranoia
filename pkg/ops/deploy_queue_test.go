package ops

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// A deploy the owner (or the deputy-owner) asked for while an agent run is live, the deploy lock or root's CI lock is held, is a pending request, not a lost one: nothing watches the
// request file again, and the timer is off. The box's own service retries it (systemd's RestartForceExitStatus=75 on the one-shot unit, the script's exit 75 = EX_TEMPFAIL; any other failure is not retried) until it can run.
// The timer's tick (no request) still ends 0: a tick with nothing to do is not a failed unit.
func TestAWaitingDeployRequestStaysQueuedUntilTheBoxCanRunIt(t *testing.T) {
	unit, err := os.ReadFile("../../ops/units/paranoia-deploy-now.service")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"RestartForceExitStatus=75", "RestartSec="} {
		if !strings.Contains(string(unit), want) {
			t.Errorf("paranoia-deploy-now.service lacks %s: a request that waits is not tried again", want)
		}
	}
	if strings.Contains(string(unit), "SuccessExitStatus") || strings.Contains(string(unit), "Restart=on-failure") {
		t.Error("SuccessExitStatus ends the retry; Restart=on-failure would also retry a failed release")
	}
	timer, _ := os.ReadFile("../../ops/units/paranoia-autodeploy.service")
	if strings.Contains(string(timer), "Restart=") {
		t.Error("the timer's unit retries: a tick with nothing to do must end 0, and the timer is the retry there")
	}
	script, err := os.ReadFile("../../ops/autodeploy.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(script)
	if !strings.Contains(s, "later()") || !strings.Contains(s, "exit 75") {
		t.Fatal("the script has no queued exit (later(), exit 75)")
	}
	// every wait for a lock or a live run goes through later(); none of them answers a request with exit 0
	for _, line := range strings.Split(s, "\n") {
		if regexp.MustCompile(`status waiting .*(Another deploy|root's CI lock|agent run\(s\) are live)`).MatchString(line) {
			t.Errorf("a wait that answers a request and exits 0: %s", strings.TrimSpace(line))
		}
	}
	if n := strings.Count(s, "later \""); n != 4 {
		t.Errorf("%d waits go through later(), want 4 (deploy lock, CI lock, live runs for an update and for Connect harness-memory)", n)
	}
	if !strings.Contains(s, "queued") {
		t.Error("the status text does not say the deploy is queued")
	}
}
