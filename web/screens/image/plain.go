package image

import "strings"

// refusalFix is a refusal of the page in the owner's words and the place on the page (or another page) that fixes it.
type refusalFix struct{ Words, Href, Label string }

// checkRefusal is why a Check could not run, said as the owner can act on it: Podman's own text ("exit status 125: Error: parsing reference ...") says nothing to them. The image stays
// not checked and nothing is refused on it, which the words say; the link is the field that fixes it.
func checkRefusal(err error) refusalFix {
	pin := refusalFix{Href: "#image-on-box", Label: "Pin an image on this box"}
	t := strings.ToLower(err.Error())
	switch {
	case strings.Contains(t, "no digest recorded"):
		pin.Words = "No image is pinned for this project yet, so there is nothing to check. Pin an image that is on this box, or build one under Advanced, then press Check."
	case strings.Contains(t, "exit status") || strings.Contains(t, "reference") || strings.Contains(t, "no such image") || strings.Contains(t, "podman"):
		pin.Words = "The image could not be started to check it: it may not be on this machine, or it is not a valid image. Pin an image that is on this box, or build one under Advanced, then press Check again. Until then nothing is refused on it."
	default:
		pin.Words = "The check could not be run just now. The image stays not checked and nothing is refused on it. Press Check again, or Pin another image that is on this box."
	}
	return pin
}
