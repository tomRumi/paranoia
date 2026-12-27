// Package blockfix is the one default page that fixes a stop when its finding named none: the card, its board tile and the run page all read it, so the three never link to three pages.
package blockfix

import (
	"encoding/json"
	"regexp"
	"strings"

	"agent_orchestrator/pkg/boximages"
)

// ImageNotBuilt matches the words of a run or a block whose cause is a box image (the tools image) that is not built on this machine. The project's own image that is "not on this machine"
// (pkg/launcher/step.go) is not one: it is fixed on the project's Environment image page, which its block records.
var ImageNotBuilt = regexp.MustCompile(`(?i)image \S+ is not (built|usable)|trying to pull|image .* not built`)

// KeyRefused matches the engine's words for a run its provider refused (exit 11): "Authentication failed with provider <name>: check its key." The provider's name is the first group.
var KeyRefused = regexp.MustCompile(`Authentication failed with provider ([a-z0-9]+(?:-[a-z0-9]+)*):`)

// UnknownModel is the one sentence for a run whose provider does not know its model (a card's block and a chat or check turn's failure).
func UnknownModel(provider, model string) string {
	return "Provider " + provider + " does not know the model " + model + ": the name may be wrong, or not part of your subscription or account. Check the names on the provider's Models page. An agent set to Latest takes a wrong newest name until you switch it off there."
}

// ModelUnknown matches UnknownModel; the provider's name is the first group.
var ModelUnknown = regexp.MustCompile(`Provider ([a-z0-9]+(?:-[a-z0-9]+)*) does not know the model `)

// DiskFilled matches the reason of a run ended because it filled the disk (runlimit.Hit.DiskWords): the Health page has the alert and the disk's reading.
var DiskFilled = regexp.MustCompile(`^This run filled the disk:`)

// ModelsPage is the page a provider's model names are kept on.
func ModelsPage(provider string) (href, label string) {
	return "/integrations/providers/" + provider + "/models", "Open the Models page"
}

// SaidUnknownModel says whether the harness's report (result.json) says the provider did not know the run's model.
func SaidUnknownModel(report []byte) bool {
	var r struct {
		StopReason string `json:"stop_reason"`
	}
	return json.Unmarshal(report, &r) == nil && r.StopReason == "model_not_found"
}

// For is the one page that fixes a stop when its finding named none, for the card, its board tile and the run page alike: a tools image that is not built is built on the Health
// page; a key a provider refused is changed on the provider's own key page; any other setup problem (INFRA) is read on the page of what each run gets. A block of the agent's own or the owner's has no setup page ("").
func For(tag, slug, reason string) (href, label string) {
	if m := KeyRefused.FindStringSubmatch(reason); m != nil {
		return "/integrations/providers/" + m[1] + "/key", "Change the key"
	}
	if m := ModelUnknown.FindStringSubmatch(reason); m != nil {
		return ModelsPage(m[1])
	}
	if DiskFilled.MatchString(reason) {
		return "/health", "Open Health"
	}
	if ImageNotBuilt.MatchString(reason) {
		return boximages.Fix, "Open Health"
	}
	if tag == "INFRA" && slug != "" {
		return "/projects/" + slug + "/environment/plan", "Open what each run gets"
	}
	return "", ""
}

// ImageRecipe is the page that fixes a run whose environment lacks a program, for any program of any stack: the project's Image page at its recipe section, where a package is added and
// the image rebuilt. The engine records it with the block; the card, its tile, the Inbox item and the run page link to it.
func ImageRecipe(slug string) (href, label string) {
	return "/projects/" + slug + "/environment/image#image-advanced", "Build the image from a recipe"
}

// IsImageRecipe tells a recorded fix that is the Image page's recipe section: the blocks whose Re-run, on the image the run had, ends the same way.
func IsImageRecipe(href string) bool {
	return strings.HasPrefix(href, "/projects/") && strings.HasSuffix(href, "/environment/image#image-advanced")
}

// SameImageNote warns that a Re-run meets the gap again while the project's image is still the one the run had; "" once the image has changed (the owner may have added what was missing).
func SameImageNote(imageChanged bool) string {
	if imageChanged {
		return ""
	}
	return "A Re-run with the same image meets the same gap. Change the image first, then Re-run."
}
