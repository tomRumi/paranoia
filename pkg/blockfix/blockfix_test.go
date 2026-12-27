package blockfix

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/boximages"
	"agent_orchestrator/pkg/runlimit"
)

// The tools image's words link to Health; the project's own image ("not on this machine") does not.
func TestOnlyTheToolsImageLinksToHealth(t *testing.T) {
	if h, _ := For("INFRA", "jr1", "The image localhost/ao-tools-build:1 of this run's environment is not built on this machine. Build it on the Health page."); h != "/health#box-images" {
		t.Errorf("tools image: %q", h)
	}
	if h, _ := For("INFRA", "jr1", "The image localhost/jr1-app:1 of this run's environment is not on this machine. Build it or pin another."); h != "/projects/jr1/environment/plan" {
		t.Errorf("project image: %q", h)
	}
}

// A run the provider refused (exit 11) links to that provider's Change the key, whatever the setup default would be: the key is what fixes it.
func TestARefusedKeyLinksToTheProvidersKeyPage(t *testing.T) {
	why := "Authentication failed with provider claude-max: check its key. Fix it, then Re-run. Anthropic said: 401"
	if h, l := For("INFRA", "jr1", why); h != "/integrations/providers/claude-max/key" || l != "Change the key" {
		t.Errorf("refused key: %q %q", h, l)
	}
	if h, _ := For("INFRA", "jr1", "Authentication failed with provider "); h != "/projects/jr1/environment/plan" {
		t.Errorf("a notice that names no provider keeps the default: %q", h)
	}
}

// A run that lacks a program is fixed on the project's Image page, in its recipe section; the card, its tile, the Inbox item and the run page all read this one address, and tell it by it.
func TestTheImageRecipeIsOneAddressAndRecognised(t *testing.T) {
	h, l := ImageRecipe("jr1")
	if h != "/projects/jr1/environment/image#image-advanced" || l != "Build the image from a recipe" {
		t.Errorf("%q %q", h, l)
	}
	if !IsImageRecipe(h) || IsImageRecipe("/projects/jr1/environment/plan") || IsImageRecipe("") {
		t.Errorf("recognition")
	}
	words := SameImageNote(false)
	if !strings.Contains(words, "same image") || SameImageNote(true) != "" {
		t.Errorf("the warning is for an unchanged image only: %q", words)
	}
}

// Only words that say an image is missing lead to the Box images: every such message does, a failure of the git helper for another reason does not.
func TestOnlyAMissingImageReadsAsOne(t *testing.T) {
	for _, m := range []string{
		(&boximages.MissingError{Ref: "localhost/ao-tools-build:1"}).Error(),
		"The image localhost/ao-tools-build:1 is not built on this machine (the git helper needs it).",
		"the image localhost/ao-tools-build:1 is not built on this box",
		"The image localhost/ao-tools-review:2 of this run's environment is not built on this machine.",
		"Error: Trying to pull localhost/ao-tools-build:1: connection refused",
	} {
		if !ImageNotBuilt.MatchString(m) {
			t.Errorf("a missing image is not read as one: %q", m)
		}
	}
	for _, m := range []string{
		"The git helper could not put the source project's files into this agent's copy: gitsync pull: exit status 128: no route to host",
		"The git helper could not bring the card's branch to this agent's copy: gitsync snapshot: exit status 10: the project repository does not hold the revision abc",
		"Harness claude cannot run in the image of the environment deputy-ops (version 2, docker.io/library/alpine:3@sha256:1): the image has no bash, which the harness needs.",
		"the provider's base URL is not usable",
	} {
		if ImageNotBuilt.MatchString(m) {
			t.Errorf("read as a missing image: %q", m)
		}
	}
}

// PAR-30: a run that filled the disk sends the owner to Health, not to what each run gets.
func TestAFilledDiskOpensHealth(t *testing.T) {
	if h, _ := For("INFRA", "jr1", (runlimit.Hit{Disk: true, DiskBytes: 1 << 30}).DiskWords()+" This card keeps its WIP place."); h != "/health" {
		t.Errorf("got %q", h)
	}
}
