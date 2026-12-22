// Package static embeds the vendored frontend files (htmx 4.0.1, hx-sse, SortableJS 1.15.7, Bootstrap 5.3.9), our CSS and the Paranoia logo files (copied unchanged from the design, pinned in SHA256SUMS). No npm at build or run.
package static

import "embed"

//go:embed *.js *.css *.svg
var FS embed.FS
