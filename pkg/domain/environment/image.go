package environment

import (
	"slices"
	"strings"
	"time"
)

// ProblemImage is a plan's problem with its image: none pinned, never checked, or one that lacks what the agents' programs need. It is a problem of the page (the plan the owner
// reads), never of Compose: a run is refused only on a need the image was asked about and lacks (pkg/ready), and an image never checked is "not checked", not refused.
const ProblemImage = "image"

// ImageCheck is what one image was found to hold: the commands it was asked for and the ones it did not have (read from the image itself, ao.image_checks).
type ImageCheck struct {
	Probed, Missing []string
	At              time.Time
}

// Lacks is what of needs the image was checked for and does not have, and what of needs it was never asked about.
func (c *ImageCheck) Lacks(needs []string) (missing, unchecked []string) {
	for _, n := range needs {
		switch {
		case c == nil || !slices.Contains(c.Probed, n):
			unchecked = append(unchecked, n)
		case slices.Contains(c.Missing, n):
			missing = append(missing, n)
		}
	}
	return missing, unchecked
}

// ProblemImageBuild is the problem of an image that lacks what the agents need because the build that was to give it FAILED: the cause, said once, not the symptoms.
const ProblemImageBuild = "image-build"

// ProblemImageBuilding is the problem of an image that lacks what the agents need while the build that is to give it is still running: the install queues the template's stack build and
// does not wait for it, so a project made in the first minutes holds the placeholder image until the build lands. It says so, not "pin or build one".
const ProblemImageBuilding = "image-building"

// Build states of ImageBuild.Status (ao.project_image_builds.status).
const (
	BuildRunning = "running"
	BuildFailed  = "failed"
)

// ImageBuild is the latest image build that bears on a project (its own, or the template's runtime stack that its image came from), in whatever state it is: the one read of "what is
// being done about the image". Reason is a failed build's cause in words.
type ImageBuild struct {
	ID     int64
	Status string
	Reason string
}

// Words is the finding's sentence: the build's reason, which already begins "The image could not be built" for the causes the builder names; any other reason is put after it.
func (b ImageBuild) Words() string {
	const lead = "The image could not be built"
	if strings.HasPrefix(b.Reason, lead) {
		return b.Reason
	}
	if b.Reason == "" {
		return lead + ", and the build says no more. Open the Image page to read its log"
	}
	return lead + ": " + b.Reason
}

// ImageDigestOf is the digest of a pinned image reference (ref@digest); "" for a reference that carries none.
func ImageDigestOf(image string) string {
	_, d, ok := strings.Cut(image, "@")
	if !ok {
		return ""
	}
	return d
}

// ImageFindings are the problems of image (ref@digest, as a plan holds it) given what its check found and what the installed harnesses need, in the owner's words: no digest is shown.
func ImageFindings(image string, c *ImageCheck, needs []string) []Finding {
	if ImageDigestOf(image) == "" {
		return []Finding{{Code: ProblemImage, Text: "no image is pinned, so no run can start. Open the Image page and pin or build one"}}
	}
	if len(needs) == 0 { // no installed harness asks anything of the image
		return nil
	}
	missing, unchecked := c.Lacks(needs)
	switch {
	case c == nil:
		return []Finding{{Code: ProblemImage, Text: "the image has not been checked for what the agents' programs need (" + strings.Join(needs, ", ") + "), so a run on it may fail. Check the image on the Image page"}}
	case len(missing) > 0:
		return []Finding{{Code: ProblemImage, Text: "the image lacks " + strings.Join(missing, ", ") + ", which the agents' programs need, so a run on it is refused. Open the Image page and pin or build an image that has them"}}
	case len(unchecked) > 0:
		return []Finding{{Code: ProblemImage, Text: "the image has not been checked for " + strings.Join(unchecked, ", ") + ", which the agents' programs need. Check the image again on the Image page"}}
	}
	return nil
}
