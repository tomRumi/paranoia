// Package envimage resolves an image that is on this box to the digest and labels a run is pinned to (design 6, "image by digest"). The admin command env-image and the Setup page's
// "Pin image" both call Resolve, as the user that owns the images: one copy of how a digest is found.
package envimage

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Info is what podman says about an image: its repository reference, its digest, and what the image says it carries (labels set by its Containerfile: ao.tools, the stdio MCP servers inside it, and
// ao.browser, that it holds a browser to be run under the browser profile). An image without the labels has no Tools and Browser false.
type Info struct {
	Ref, Digest string
	Tools       []string
	Browser     bool
}

// Resolve asks podman (the PODMAN binary, default "podman") for the digest of image. The image must be built or pulled on this box already.
func Resolve(ctx context.Context, podman, image string) (Info, error) {
	if podman == "" {
		podman = "podman"
	}
	out, err := exec.CommandContext(ctx, podman, "image", "inspect", image, "--format", "{{index .RepoDigests 0}}").Output()
	rd := strings.TrimSpace(string(out))
	i := strings.LastIndex(rd, "@sha256:")
	if err != nil || i < 0 {
		return Info{}, fmt.Errorf("podman does not know a digest for %s (is it built on this box?)", image)
	}
	info := Info{Ref: rd[:i], Digest: rd[i+1:]}
	lab, _ := exec.CommandContext(ctx, podman, "image", "inspect", image, "--format", `{{index .Labels "ao.tools"}}|{{index .Labels "ao.browser"}}`).Output()
	tools, browser, _ := strings.Cut(strings.TrimSpace(string(lab)), "|")
	if tools != "" && tools != "<no value>" {
		info.Tools = strings.Split(tools, ",")
	}
	info.Browser = browser == "true"
	return info, nil
}
