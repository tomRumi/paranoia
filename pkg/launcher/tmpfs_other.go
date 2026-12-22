//go:build !linux

package launcher

// isTmpfs: the launcher runs on Linux only (rootless podman); elsewhere (a developer's Mac running the unit tests) the check is not made.
func isTmpfs(string) error { return nil }
