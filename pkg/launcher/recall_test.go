package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

type openOnly struct{}

func (openOnly) Open(context.Context, contract.WakeSpec, string) error { return nil }
func (openOnly) RunEnv(context.Context, contract.WakeSpec) (contract.RunSecrets, error) {
	return contract.RunSecrets{}, nil
}
func (openOnly) Result(context.Context, string) (json.RawMessage, error) { return nil, nil }

// recallWalls is a Walls whose podman is a script that answers yes to everything and names one subnet, so Prepare runs end to end without containers.
func recallWalls(t *testing.T) (*Walls, contract.WakeSpec) {
	t.Helper()
	d := t.TempDir()
	stub := filepath.Join(d, "podman")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\ncase \"$1 $2\" in 'network inspect') echo 10.91.100.0/24;; esac\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(d, "lists"), 0o755)
	w := &Walls{Step: Step{Podman: stub, RunDir: filepath.Join(d, "runs"), Instance: "t"},
		Net:        NetConfig{Base: "10.91", First: 100, Last: 200, Squid: "squid", ListsDir: filepath.Join(d, "lists")},
		SocketRoot: filepath.Join(d, "sock"),
		Broker:     openOnly{}}
	return w, contract.WakeSpec{RunKey: "card:x:p1:n1", Name: "ao-recall-t", Image: "img", Verb: "start", Mode: "ro", Instance: "t"}
}

// D17: Prepare asks memory after the run's socket is open and BEFORE the render, with the run's socket directory, so ready.md holds the recall whether or not the agent calls memory. Delete the
// call in Prepare and this fails (nothing else in the build covers the wiring). No database, no containers.
func TestPrepareRecallsBeforeTheRenderThroughTheRunsSocket(t *testing.T) {
	w, sp := recallWalls(t)
	var recalled, dir string
	w.Recall = func(_ context.Context, got contract.WakeSpec, socketDir string) error {
		recalled, dir = got.RunKey, socketDir
		return nil
	}
	w.Render = func(context.Context, contract.WakeSpec) (map[string][]byte, error) {
		return map[string][]byte{"inbox/ready.md": []byte("recalled:" + recalled)}, nil
	}
	if _, err := w.Prepare(context.Background(), sp); err != nil {
		t.Fatal(err)
	}
	if recalled != sp.RunKey || dir != filepath.Join(w.SocketRoot, sp.Name) {
		t.Fatalf("Recall saw run %q and socket dir %q", recalled, dir)
	}
	b, _ := os.ReadFile(filepath.Join(w.RunDir, sp.Name, "inbox", "ready.md"))
	if !strings.Contains(string(b), "recalled:"+sp.RunKey) {
		t.Errorf("the recall was not made before the render: %q", b)
	}
}

// "Never blocks": a recall that returns an error (the database could not be written) is logged and the run still starts, told by its brief that memory was not recalled.
func TestARecallThatErrorsDoesNotStopPrepare(t *testing.T) {
	w, sp := recallWalls(t)
	w.Recall = func(context.Context, contract.WakeSpec, string) error { return errors.New("database is down") }
	rendered := false
	w.Render = func(context.Context, contract.WakeSpec) (map[string][]byte, error) {
		rendered = true
		return nil, nil
	}
	if _, err := w.Prepare(context.Background(), sp); err != nil {
		t.Fatalf("a failing recall stopped the run: %v", err)
	}
	if !rendered {
		t.Error("the brief was not rendered")
	}
}
