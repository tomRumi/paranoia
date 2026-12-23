package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Whether podman failed to run the ready container is read from its exit code (podman-run(1): 125 is podman's own error), not from the words of its output. The answer decides whether the
// card is told the host is broken or the harness did not follow its contract.
func TestPodmanFailedIsReadFromTheExitCode(t *testing.T) {
	exit := func(code string) error {
		return exec.CommandContext(context.Background(), "sh", "-c", "exit "+code).Run()
	}
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"no error", nil, false},
		{"podman's own error, 125", exit("125"), true},
		{"the container ended with 1", exit("1"), false},
		{"the container ended with 126", exit("126"), false},
		{"podman could not be run at all", errors.New("fork/exec podman: no such file"), true},
	} {
		if got := podmanFailed(c.err); got != c.want {
			t.Errorf("%s: podmanFailed = %v, want %v", c.name, got, c.want)
		}
	}
}

// With no answer file, a container podman could not start is an error of the host; one that ran and wrote nothing is the harness not following the contract.
func TestNoAnswerFileIsTheHostsOrTheHarnessAccordingToWhatHappened(t *testing.T) {
	file := filepath.Join(t.TempDir(), "outbox", "ready.json")
	os.MkdirAll(filepath.Dir(file), 0o755)
	if _, err := readReport(file, "Error: cannot start", true); err == nil {
		t.Error("a container that could not be started was reported as the harness's failure")
	}
	r, err := readReport(file, "something", false)
	if err != nil || r.Ready || len(r.Problems) != 1 || r.Problems[0].Code != "harness_no_answer" {
		t.Errorf("a container that ran and wrote nothing: %+v %v", r, err)
	}
}

func TestAHarnessThatSaidALotIsReportedWithAllOfItOrTheMark(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ready.json")
	r, err := readReport(file, strings.Repeat("podman says\n", 50)+"END-out", false)
	if err != nil || !strings.Contains(r.Problems[0].Text, "END-out") {
		t.Errorf("the output is cut: %+v %v", r, err)
	}
	if r, _ = readReport(file, strings.Repeat("x", 9000), false); !strings.Contains(r.Problems[0].Text, "(cut; the rest is not kept)") {
		t.Errorf("a cut output that does not say so: %.200s", r.Problems[0].Text)
	}
}
