// Package fakes holds the launcher doubles of the tests and the CI drivers. The product binary (cmd/ao) does not import it (ci/imports.sh): the only launcher a product run has is
// launcher.Walls.
package fakes

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/launcher"
)

// StepRunner is the slice-1 step runner: a plain container with the harness tree mounted, no network, a read-only root, memory and pid limits, and a FAKE harness that reads
// /config/fake.json. It has no walls, no broker and no readiness check, and it believes the verdict file the run leaves: that is why it is a double and not a product launcher.
type StepRunner struct {
	launcher.Step
	// Script returns the content of /config/fake.json for a run: what the fake harness does. nil = DefaultScript.
	Script func(contract.WakeSpec) []byte
}

// DefaultScript: run 3 s, write 5 events, report verdict pass.
func DefaultScript(contract.WakeSpec) []byte {
	return []byte(`{"sleep":3,"events":5,"verdict":"pass","summary":"placeholder run finished"}`)
}

// Prepare is Step.Prepare with the permission of the slice-1 runner (its container user is not mapped, so it must be able to write the run's directories) and the fake harness's files.
func (s *StepRunner) Prepare(ctx context.Context, sp contract.WakeSpec) (contract.WakeSpec, error) {
	sp, err := s.Step.Prepare(ctx, sp)
	if err != nil {
		return sp, err
	}
	d, ws := s.Dir(sp.Name), s.Workspace(sp)
	for _, p := range []string{filepath.Join(d, "config"), filepath.Join(d, "outbox"), filepath.Join(d, "inbox"), filepath.Join(ws, "state"), filepath.Join(ws, "work")} {
		os.Chmod(p, 0o777)
	}
	files, err := s.Files(ctx, sp)
	if err != nil {
		return sp, err
	}
	for rel, b := range files {
		if err := os.WriteFile(filepath.Join(d, rel), b, 0o644); err != nil {
			return sp, err
		}
	}
	return sp, nil
}

// Files are what the fake harness is given to read: config/role.json, config/fake.json (the script) and inbox/msg.json. A double that runs the fake harness under the walled launcher
// hands them over as launcher.Step.Render.
func (s *StepRunner) Files(_ context.Context, sp contract.WakeSpec) (map[string][]byte, error) {
	role, _ := json.Marshal(map[string]any{"harness": "fake", "project": sp.Project, "card": sp.CardKey, "card_uid": sp.CardUID, "agent": sp.Agent, "run": sp.RunKey, "mode": sp.Mode, "model": "fake-model"})
	script := s.Script
	if script == nil {
		script = DefaultScript
	}
	text := sp.CardTitle
	if sp.Message != "" { // a wake with something to say (the owner's answer) says it
		text = sp.Message
	}
	msg, _ := json.Marshal(map[string]string{"card": sp.CardKey, "text": text})
	return map[string][]byte{"config/role.json": role, "config/fake.json": script(sp), "inbox/msg.json": msg}, nil
}

// Start runs the container detached.
func (s *StepRunner) Start(ctx context.Context, sp contract.WakeSpec) error {
	return s.runCmd(ctx, sp, "run", "-d")
}

// CreateOnly makes the container as Start would and does not start it: the state a `podman run` that was cut short leaves behind. The soak uses it.
func (s *StepRunner) CreateOnly(ctx context.Context, sp contract.WakeSpec) error {
	return s.runCmd(ctx, sp, "create")
}

func (s *StepRunner) runCmd(ctx context.Context, sp contract.WakeSpec, sub ...string) error {
	d, ws := s.Dir(sp.Name), s.Workspace(sp)
	args := append(append([]string{}, sub...), "--name", sp.Name, "--label", "ao.instance="+sp.Instance, "--label", "ao.run="+sp.RunKey)
	args = append(args, "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--memory", "128m", "--pids-limit", "64", "--tmpfs", "/tmp:rw,noexec,nosuid,size=16m",
		"-v", filepath.Join(d, "config")+":/config:ro", "-v", filepath.Join(d, "inbox")+":/inbox:ro", "-v", filepath.Join(d, "outbox")+":/outbox:rw",
		"-v", filepath.Join(ws, "state")+":/state:rw", "-v", filepath.Join(ws, "work")+":/work:"+sp.Mode, "-v", sp.Harness+":/opt/harness:ro",
		"-e", "FACTORY_MODE="+sp.Mode, sp.Image, "/bin/sh", "/opt/harness/run", sp.Verb, "/inbox/msg.json")
	if out, err := s.Pod(ctx, args...); err != nil {
		return fmt.Errorf("podman %s: %v: %s", sub[0], err, out)
	}
	return nil
}

// Inspect: the slice-1 runner has no broker, so the typed result of an exited run is the file the run left.
func (s *StepRunner) Inspect(ctx context.Context, name string) (contract.ContainerState, error) {
	st, err := s.Step.Inspect(ctx, name)
	if err == nil && st.Status == "exited" {
		st.Result = st.Report
	}
	return st, err
}
