package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// okPodman answers every call with success: the image "exists".
func okPodman(t *testing.T) string {
	t.Helper()
	stub := filepath.Join(t.TempDir(), "podman")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return stub
}

func wake(name, card, agent, verb string) contract.WakeSpec {
	return contract.WakeSpec{RunKey: name, Name: name, Image: "localhost/x@sha256:" + strings.Repeat("a", 64), Harness: "/h", Verb: verb, Mode: "rw", Project: "p", CardKey: "P-1", CardUID: card, CardTitle: "t", Agent: agent,
		Instance: "ci"}
}

// Finding 2: the work and the session of an agent on a card outlive the run. Two runs of the same agent on the same card (a retry, a Re-run) get the same /state and /work, and
// their own config, inbox and outbox; another card or another agent gets another directory.
func TestRunsOfOneAgentOnOneCardShareTheirWorkspace(t *testing.T) {
	s := &Step{Podman: okPodman(t), RunDir: t.TempDir()}
	ctx := context.Background()
	for _, sp := range []contract.WakeSpec{wake("r1", "card1", "engineer", "start"), wake("r2", "card1", "engineer", "start"), wake("r3", "card2", "engineer", "start"), wake("r4", "card1", "tester", "start")} {
		if _, err := s.Prepare(ctx, sp); err != nil {
			t.Fatal(err)
		}
	}
	a, b, otherCard, otherAgent := s.Workspace(wake("r1", "card1", "engineer", "")), s.Workspace(wake("r2", "card1", "engineer", "")), s.Workspace(wake("r3", "card2", "engineer", "")), s.Workspace(wake("r4", "card1", "tester", ""))
	if a != b {
		t.Fatalf("a Re-run got another directory: %s and %s", a, b)
	}
	if a == otherCard || a == otherAgent {
		t.Fatalf("another card or agent shares the directory: %s %s %s", a, otherCard, otherAgent)
	}
	os.WriteFile(filepath.Join(a, "work", "keep.txt"), []byte("work"), 0o644)
	if _, err := os.Stat(filepath.Join(b, "work", "keep.txt")); err != nil {
		t.Fatalf("the second run does not see the first run's file: %v", err)
	}
	for _, sub := range []string{"config", "inbox", "outbox"} {
		if _, err := os.Stat(filepath.Join(s.Dir("r1"), sub)); err != nil {
			t.Errorf("run r1 has no %s of its own: %v", sub, err)
		}
	}
	if _, err := os.Stat(filepath.Join(s.Dir("r1"), "state")); err == nil {
		t.Error("the run's own directory holds a /state: it belongs to the agent's directory")
	}
}

// A continuation needs a session. `deliver` with none is the first wake of a session (the harness would answer exit 10, and a Re-run would meet it again).
func TestDeliverWithoutASessionIsAStart(t *testing.T) {
	s := &Step{Podman: okPodman(t), RunDir: t.TempDir()}
	ctx := context.Background()
	sp, err := s.Prepare(ctx, wake("r1", "card1", "engineer", "deliver"))
	if err != nil || sp.Verb != "start" {
		t.Fatalf("deliver with no session = %q (%v), want start", sp.Verb, err)
	}
	os.WriteFile(filepath.Join(s.Workspace(sp), "state", "session"), []byte("sess-1\n"), 0o644)
	sp, err = s.Prepare(ctx, wake("r2", "card1", "engineer", "deliver"))
	if err != nil || sp.Verb != "deliver" {
		t.Fatalf("deliver with a session = %q (%v), want deliver", sp.Verb, err)
	}
	if sp, _ = s.Prepare(ctx, wake("r3", "card1", "engineer", "start")); sp.Verb != "start" {
		t.Fatalf("start became %q", sp.Verb)
	}
}

// The directories are private to the engine's user from the moment they exist (the container is mapped to that uid).
func TestDirectoriesAreCreatedWithTheirFinalPermission(t *testing.T) {
	s := &Step{Podman: okPodman(t), RunDir: t.TempDir()}
	sp := wake("r1", "card1", "engineer", "start")
	if _, err := s.Prepare(context.Background(), sp); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(s.Dir("r1"), "config"), filepath.Join(s.Dir("r1"), "outbox"), filepath.Join(s.Workspace(sp), "state"), filepath.Join(s.Workspace(sp), "work")} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v, want 700", p, fi, err)
		}
	}
}

// /state is the agent's: a "session" that is a link out of the directory, or a pipe, is no session (the host reads it through agentfs and follows nothing).
func TestASessionThatIsALinkOutOfStateIsNoSession(t *testing.T) {
	s := &Step{Podman: okPodman(t), RunDir: t.TempDir()}
	ctx := context.Background()
	sp, _ := s.Prepare(ctx, wake("r1", "card1", "engineer", "start"))
	outside := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(outside, []byte("CANARY"), 0o600)
	os.Symlink(outside, filepath.Join(s.Workspace(sp), "state", "session"))
	if got, _ := s.Prepare(ctx, wake("r2", "card1", "engineer", "deliver")); got.Verb != "start" {
		t.Fatalf("a link out of /state counted as a session: %q", got.Verb)
	}
}

// A chat turn's pictures are rendered into inbox/attachments, which the container mounts read-only with the rest of /inbox; any other path outside config and inbox is still refused.
func TestRenderedPicturesAreWrittenUnderTheInboxAndNothingElseDeeper(t *testing.T) {
	s := &Step{Podman: okPodman(t), RunDir: t.TempDir()}
	ctx := context.Background()
	sp := wake("r1", "", "", "start")
	if _, err := s.Prepare(ctx, sp); err != nil {
		t.Fatal(err)
	}
	s.Render = func(context.Context, contract.WakeSpec) (map[string][]byte, error) {
		return map[string][]byte{"inbox/msg.json": []byte("{}"), "inbox/attachments/1.png": []byte("PNG")}, nil
	}
	if err := s.writeRendered(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(s.Dir("r1"), "inbox", "attachments", "1.png")); err != nil || string(b) != "PNG" {
		t.Fatalf("the picture is in the inbox: %q %v", b, err)
	}
	for _, bad := range []string{"inbox/other/1.png", "outbox/x", "inbox/attachments/sub/1.png"} {
		s.Render = func(context.Context, contract.WakeSpec) (map[string][]byte, error) {
			return map[string][]byte{bad: []byte("x")}, nil
		}
		if err := s.writeRendered(ctx, sp); err == nil {
			t.Errorf("%s was written", bad)
		}
	}
}
