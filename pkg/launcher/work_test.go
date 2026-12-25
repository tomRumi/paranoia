package launcher

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/boximages"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/ready"
)

// M5.3: a conflict between the card's branch and an agent's own copy is a configuration problem that NAMES THE FILES (the card is Blocked INFRA in words, a person settles it); a helper that could
// not run is an environment problem that comes back by itself.
func TestAGitConflictBlocksInWordsAndNamesTheFiles(t *testing.T) {
	err := workProblem(&gitsync.ConflictError{Files: []string{"notes.txt", "src/a.go"}}, false)
	var pe *ready.ProblemError
	if !errors.As(err, &pe) || pe.Problem.Class != ready.Configuration || pe.Problem.Code != "git_conflict" {
		t.Fatalf("a conflict is a configuration problem, got %v", err)
	}
	if !strings.Contains(pe.Problem.Text, "notes.txt") || !strings.Contains(pe.Problem.Text, "src/a.go") {
		t.Fatalf("the files are named: %q", pe.Problem.Text)
	}
	err = workProblem(errors.New("podman: no space left"), false)
	if !errors.As(err, &pe) || pe.Problem.Class != ready.Environment {
		t.Fatalf("a helper that could not run comes back by itself: %v", err)
	}
	for _, e := range []error{errors.New("no route to host"), &boximages.MissingError{Ref: "localhost/ao-tools-build:1"}} { // a chat or check has no card to speak of
		if !errors.As(workProblem(e, true), &pe) || strings.Contains(pe.Problem.Text, "card") || strings.Contains(pe.Problem.Text, "Re-run") {
			t.Fatalf("a run with no card speaks of one: %q", pe.Problem.Text)
		}
	}
}

// M5.3: a card's workspaces stay until it is Done, then go to trash/, and trash is wiped at 14 days.
func TestWorkspacesStayUntilDoneThenGoToTrashAndAreWipedAfterFourteenDays(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"ws-AAA-engineer", "ws-AAA-reviewer", "ws-BBB-engineer", "some-run-container"} {
		os.MkdirAll(filepath.Join(d, n, "work"), 0o755)
	}
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	acts, err := SweepWorkspaces(d, []string{"AAA"}, nil, nil, now, true)
	if err != nil || len(acts) != 2 {
		t.Fatalf("a dry run reports the two workspaces of the Done card and moves nothing: %v %v", acts, err)
	}
	if _, err := os.Stat(filepath.Join(d, "ws-AAA-engineer")); err != nil {
		t.Fatal("a dry run moved something")
	}
	if _, err := SweepWorkspaces(d, []string{"AAA"}, nil, nil, now, false); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"ws-BBB-engineer", "some-run-container"} {
		if _, err := os.Stat(filepath.Join(d, n)); err != nil {
			t.Fatalf("%s belongs to a card that is not Done (or is a run's own directory): it must stay", n)
		}
	}
	if _, err := os.Stat(filepath.Join(d, "trash", "2026-11-20", "ws-AAA-reviewer", "work")); err != nil {
		t.Fatalf("the Done card's workspace is in trash/: %v", err)
	}
	old := filepath.Join(d, "trash", "2026-11-01")
	os.MkdirAll(old, 0o755)
	if _, err := SweepWorkspaces(d, nil, nil, nil, now, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err == nil {
		t.Fatal("trash older than 14 days must be wiped")
	}
	if _, err := os.Stat(filepath.Join(d, "trash", "2026-11-20")); err != nil {
		t.Fatal("trash younger than 14 days must stay")
	}
}

// F1: one workspace that cannot be moved (a same-day name already in trash/) is reported and the sweep goes on with the others; it does not stop at the first.
func TestOneClashInTheTrashSweepDoesNotAbortTheRest(t *testing.T) {
	d := t.TempDir()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for _, n := range []string{"ws-AAA-engineer", "ws-AAA-reviewer", "ws-BBB-engineer"} {
		os.MkdirAll(filepath.Join(d, n, "work"), 0o755)
	}
	os.MkdirAll(filepath.Join(d, "trash", "2026-11-20", "ws-AAA-engineer", "work"), 0o755) // an earlier sweep of the same day left this one, with files in it
	os.WriteFile(filepath.Join(d, "trash", "2026-11-20", "ws-AAA-engineer", "work", "old.txt"), []byte("x"), 0o644)
	acts, err := SweepWorkspaces(d, []string{"AAA", "BBB"}, nil, nil, now, false)
	if err != nil {
		t.Fatalf("a name already in trash is not a failure of the sweep: %v (%v)", err, acts)
	}
	for _, n := range []string{"ws-AAA-engineer", "ws-AAA-reviewer", "ws-BBB-engineer"} {
		if _, err := os.Stat(filepath.Join(d, n)); err == nil {
			t.Errorf("%s was not moved: the sweep stopped at a clash", n)
		}
	}
	if _, err := os.Stat(filepath.Join(d, "trash", "2026-11-20", "ws-AAA-engineer", "work", "old.txt")); err != nil {
		t.Error("what an earlier sweep put in trash was replaced")
	}
}

// F1: a workspace whose run's work is not recorded as taken back is not moved: it may hold the only copy of a commit. It is reported by name, and the card's other workspaces still go.
func TestAWorkspaceWhoseWorkWasNotTakenBackStaysAndIsReported(t *testing.T) {
	d := t.TempDir()
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for _, n := range []string{"ws-AAA-engineer", "ws-AAA-reviewer"} {
		os.MkdirAll(filepath.Join(d, n, "work"), 0o755)
	}
	acts, err := SweepWorkspaces(d, []string{"AAA"}, map[string]bool{"ws-AAA-engineer": true}, nil, now, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "ws-AAA-engineer", "work")); err != nil {
		t.Fatal("a workspace with work not taken back was moved to trash")
	}
	if _, err := os.Stat(filepath.Join(d, "trash", "2026-11-20", "ws-AAA-reviewer")); err != nil {
		t.Fatal("the other workspace of the Done card stays too")
	}
	var said bool
	for _, a := range acts {
		if strings.Contains(a, "ws-AAA-engineer") && strings.Contains(a, "not taken back") {
			said = true
		}
	}
	if !said {
		t.Fatalf("the skipped workspace is reported by name and reason: %v", acts)
	}
}
