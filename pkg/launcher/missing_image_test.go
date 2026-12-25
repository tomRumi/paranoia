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
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/ready"
)

// noImagePodman is a podman that has no image at all: `image exists` says no, anything else would be a pull or a start the test must never reach.
func noImagePodman(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	stub := filepath.Join(dir, "podman")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\n[ \"$1 $2\" = \"image exists\" ] && exit 1\necho \"unexpected podman call: $*\" >&2\nexit 99\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A card whose git helper image is not built on this box (a fresh install: nothing builds it) must not retry for ever in silence. The finding is a configuration problem (it does not
// come back by itself: somebody has to build the image), so the card Blocks INFRA, and its words say what is missing and what to do.
func TestAMissingGitHelperImageBlocksInWordsAndSaysWhatToDo(t *testing.T) {
	t.Setenv("PATH", noImagePodman(t)+string(os.PathListSeparator)+os.Getenv("PATH"))
	script, _ := filepath.Abs("../../ops/git/gitsync.sh")
	gs := &gitsync.Store{Script: script, Dir: t.TempDir(), Image: "localhost/ao-tools-build:1"}
	if err := gs.Init(context.Background(), "proj", ""); err != nil {
		t.Fatal(err)
	}
	_, err := gs.Prepare(context.Background(), "proj", "P-1", t.TempDir(), false)
	if err == nil {
		t.Fatal("a helper image that is not there must fail the preparation")
	}
	var pe *ready.ProblemError
	if !errors.As(workProblem(err, false), &pe) {
		t.Fatalf("the failure is a finding of the readiness check, got %v", err)
	}
	if pe.Problem.Class != ready.Configuration || pe.Problem.Code != "image_missing" {
		t.Fatalf("a missing image does not come back by itself, so the card Blocks: class %s code %s (%s)", pe.Problem.Class, pe.Problem.Code, pe.Problem.Text)
	}
	for _, want := range []string{"localhost/ao-tools-build:1", "not built", "Health page", "Box images", "Re-run"} {
		if !strings.Contains(pe.Problem.Text, want) {
			t.Fatalf("the words must say %q: %q", want, pe.Problem.Text)
		}
	}
	// review round 2: the reason names what needs the image; it does not repeat "not built" inside the parentheses
	const sentence = "The image localhost/ao-tools-build:1 is not built on this machine (the git helper needs it), so no card of a project with code can run. Build it on the Health page, under Box images, then Re-run."
	if pe.Problem.Text != sentence {
		t.Fatalf("the sentence reads %q, want %q", pe.Problem.Text, sentence)
	}
	// review of PR #48, finding 1: the owner has no GUI way to "deploy" a box whose main is deployed, and a script path is no help to them. The words name no script and no
	// deploy, and the finding carries the link to the Health page's Box images, where Build builds it.
	for _, bad := range []string{"exit status", "connection refused", "ops/", ".sh", "Deploy"} {
		if strings.Contains(pe.Problem.Text, bad) {
			t.Fatalf("no raw log, script or deploy in the words (%q): %q", bad, pe.Problem.Text)
		}
	}
	wantFix(t, pe.Problem, "/health#box-images")
}

// wantFix holds that the finding links to href: its JSON (what the engine records with the block) carries {"fix":{"href":...}}.
func wantFix(t *testing.T, p any, href string) {
	t.Helper()
	raw, _ := json.Marshal(p)
	var got struct {
		Fix struct{ Href, Label string }
	}
	json.Unmarshal(raw, &got)
	if got.Fix.Href != href || got.Fix.Label == "" {
		t.Fatalf("the finding must link to %s with a label, it is %s", href, raw)
	}
}

// The same for the run's own image: Step.Prepare found it missing and said so in a plain error the engine retried; it is the same finding. A box image (the system's environments)
// links to the Health page's Box images; any other image to the project's Image page, where it is built or another is pinned.
func TestAMissingRunImageBlocksInWords(t *testing.T) {
	s := &Step{Podman: filepath.Join(noImagePodman(t), "podman"), RunDir: t.TempDir()}
	for img, fix := range map[string]string{"localhost/ao-env-shop:3": "/projects/shop/environment/image", "localhost/ao-tools-review:2@sha256:abc": "/health#box-images"} {
		_, err := s.Prepare(context.Background(), contract.WakeSpec{Name: "ao-x", Image: img, Project: "shop"})
		var pe *ready.ProblemError
		if !errors.As(err, &pe) || pe.Problem.Class != ready.Configuration || pe.Problem.Code != "image_missing" {
			t.Fatalf("a missing run image is a configuration finding: %v", err)
		}
		if !strings.Contains(pe.Problem.Text, img) || !strings.Contains(pe.Problem.Text, "Re-run") || strings.Contains(pe.Problem.Text, "podman pull") {
			t.Fatalf("the words name the image and say what to do in the GUI: %q", pe.Problem.Text)
		}
		wantFix(t, pe.Problem, fix)
	}
}
