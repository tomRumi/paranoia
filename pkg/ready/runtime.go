package ready

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// harnessNeeds: a harness whose manifest names commands it needs in the image ("needs": bash, jq, ..., ops/harness-stage.sh) cannot start in an image that was checked for them
// and lacks one (ao.image_checks, read from the image itself when it was built or pinned, pkg/imagebuild probe.go). It is said in words before the run, naming what is missing,
// never a run that fails with "not found". An image never checked, or a need it was not asked about, is not judged: nothing is refused on what is not known.
func (h *Host) harnessNeeds(_ context.Context, f facts) *Problem {
	var m struct {
		Needs []string `json:"needs"`
	}
	if json.Unmarshal(f.Manifest, &m) != nil {
		return nil
	}
	var lack []string
	for _, n := range m.Needs {
		if slices.Contains(f.ImageMissing, n) {
			lack = append(lack, n)
		}
	}
	if len(lack) == 0 {
		return nil
	}
	where := "the environment's page"
	if f.Project != "" {
		where = "the project's Environment → Image page (/projects/" + f.Project + "/environment/image): start from the runtime stack and Build"
	}
	return &Problem{Class: Configuration, Text: fmt.Sprintf("Harness %s cannot run in the image of the environment %s (version %d, %s): the image has no %s, which the harness needs. "+
		"Use an image that has them (the runtime stack carries them): %s. The fake harness runs in any image.",
		f.HarnessName, f.EnvName, f.EnvVersion, f.ImageRef, strings.Join(lack, ", "), where)}
}
