// Package images holds the images the release ships, embedded in the binary: the stacks (design v3 M4 §7: stacks/<name>/Containerfile and stacks/<name>/hosts), which
// pkg/imagebuild reads, and the box images (tools/images.txt and their Containerfiles), which pkg/boximages builds.
package images

import "embed"

//go:embed stacks
var FS embed.FS

//go:embed tools
var Tools embed.FS
