package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// stubBroker is the part of the broker the launcher asks about a result.
type stubBroker struct {
	res   json.RawMessage
	err   error
	env   map[string]string
	files map[string]string
}

func (b stubBroker) Open(context.Context, contract.WakeSpec, string) error { return nil }
func (b stubBroker) RunEnv(context.Context, contract.WakeSpec) (contract.RunSecrets, error) {
	return contract.RunSecrets{Env: b.env, Files: b.files}, nil
}
func (b stubBroker) Result(context.Context, string) (json.RawMessage, error) { return b.res, b.err }

// exitedPodman is a podman that says the container exists and has exited with 0.
func exitedPodman(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	stub := filepath.Join(dir, "podman")
	script := "#!/bin/sh\ncase \"$1\" in container) exit 0;; inspect) echo 'exited 0 false';; esac\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return stub
}

// Finding 1: the verdict of a run is what its agent told the broker, and not what a file in its outbox says. Here the file claims "pass" and the agent recorded "bug": the
// walled launcher must report "bug"; with the file as the source (the old reading) it reported "pass" and a bug reached the gate as a pass.
func TestWallsReportsTheVerdictTheBrokerRecordedAndNotTheFile(t *testing.T) {
	stub := exitedPodman(t)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "ao-x", "outbox"), 0o755)
	os.WriteFile(filepath.Join(dir, "ao-x", "outbox", "result.json"), []byte(`{"verdict":"pass","summary":"the file lies"}`), 0o644)
	w := &Walls{Step: Step{Podman: stub, RunDir: dir}, Broker: stubBroker{res: json.RawMessage(`{"verdict":"bug","summary":"the agent says"}`)}}
	st, err := w.Inspect(context.Background(), "ao-x")
	if err != nil || string(st.Result) != `{"verdict":"bug","summary":"the agent says"}` {
		t.Fatalf("with a broker the result = %q (%v), want what the agent recorded", st.Result, err)
	}
	// the harness's own report (stats, the cap it stopped at) is the FILE, with a broker or not; it is never the verdict
	if string(st.Report) != `{"verdict":"pass","summary":"the file lies"}` {
		t.Fatalf("the report of an exited run is the harness's file: %q", st.Report)
	}
	// no submit_result: the file is not believed in its place
	w.Broker = stubBroker{}
	if st, err = w.Inspect(context.Background(), "ao-x"); err != nil || len(st.Result) != 0 {
		t.Fatalf("the agent recorded nothing, yet the result = %q (%v): the file's verdict was believed", st.Result, err)
	}
	// a broker that cannot be asked is an error the engine waits on, not "no result"
	w.Broker = stubBroker{err: errors.New("database down")}
	if _, err = w.Inspect(context.Background(), "ao-x"); err == nil {
		t.Fatal("an unreadable record read as no result: the run would be Blocked as having said nothing")
	}
	// a launcher with no broker has no tool: the file is all it has
	w.Broker = nil
	if st, err = w.Inspect(context.Background(), "ao-x"); err != nil || string(st.Result) != `{"verdict":"pass","summary":"the file lies"}` {
		t.Fatalf("without a broker the result = %q (%v), want the file", st.Result, err)
	}
}
