package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"agent_orchestrator/pkg/agentfs"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/ready"
)

// Ready runs the harness's `ready` verb in a short container of its own, on the run's network and with the run's mounts, and returns what it found (design 8.1, 10.1): the
// broker's real provider call and tools/list through the socket, the harness binary, a CONNECT through the proxy. The work container is not started by this call and not
// needed for it. The report is read from /outbox/ready.json, which the verb writes; a container that ends without writing it is a configuration problem in words, not a guess.
func (w *Walls) Ready(ctx context.Context, sp contract.WakeSpec) (ready.Report, error) {
	rs := w.RunSpec(sp)
	rs.Name = sp.Name + "-ready"
	rs.Verb, rs.Arg = "ready", ""
	if w.Broker != nil {
		rs.SocketDir = w.socketDir(sp.Name)
	}
	file := filepath.Join(w.Dir(sp.Name), "outbox", "ready.json")
	os.Remove(file) // an answer of an earlier check is no answer
	args, err := PodmanArgs([]string{"run", "--rm"}, rs)
	if err != nil {
		return ready.Report{}, err
	}
	w.Pod(ctx, "rm", "-f", "-v", "-t", "0", rs.Name) // a ready container that a crash left behind
	out, perr := w.Pod(ctx, args...)
	if ctx.Err() != nil {
		return ready.Report{}, ctx.Err()
	}
	return readReport(file, out, podmanFailed(perr))
}

// podmanFailed says whether podman itself failed to run the container, as opposed to the container running and ending with a code: podman-run(1) exits 125 when the error is with podman
// (a bad flag, an image or network that cannot be used), and the call fails with some other error when podman could not be started at all.
func podmanFailed(err error) bool {
	if err == nil {
		return false
	}
	var ee *exec.ExitError
	return !errors.As(err, &ee) || ee.ExitCode() == 125
}

// readReady reads /outbox/ready.json through agentfs: the verb is the agent's own code.
func readReady(file string) ([]byte, error) {
	tree, err := agentfs.Open(filepath.Dir(file))
	if err != nil {
		return nil, err
	}
	defer tree.Close()
	return tree.ReadFile(filepath.Base(file), 64<<10)
}

// readReport turns the verb's answer into a Report. No file and a container that could not be started (notStarted) is an error of the host, not of the harness; no file and a
// container that ran is the harness's own failure.
func readReport(file, out string, notStarted bool) (ready.Report, error) {
	b, err := readReady(file)
	if err != nil {
		if notStarted {
			return ready.Report{}, fmt.Errorf("the ready container could not be started: %s", firstLine(out))
		}
		r := ready.Report{}
		r.Add(ready.Problem{Code: "harness_no_answer", Class: ready.Configuration, Text: "The harness's ready check ended without an answer (" + firstLine(out) + "). The harness does not follow the contract."})
		return r, nil
	}
	var r ready.Report
	if json.Unmarshal(b, &r) != nil {
		r = ready.Report{}
		r.Add(ready.Problem{Code: "harness_bad_answer", Class: ready.Configuration, Text: "The harness's ready answer is not JSON."})
		return r, nil
	}
	if r.Problems == nil {
		r.Problems = []ready.Problem{}
	}
	if len(r.Problems) > 0 { // the verdict is what the problems say, never what a flag says
		r.Ready = false
	}
	return r, nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 160 {
		s = s[:160]
	}
	return s
}
