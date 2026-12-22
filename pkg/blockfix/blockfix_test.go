package blockfix

import (
	"strings"
	"testing"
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
