// Package seccomp makes the browser's seccomp profile (design 6.4, S8). It reads podman's own default profile and the one it generated, never a file an agent wrote.
package seccomp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// The browser's seccomp profile (design 6.4, S8). Chromium's own sandbox is ON (no --no-sandbox, ever), and its namespace sandbox calls chroot, which podman's default profile allows only with
// CAP_SYS_CHROOT, a capability the run does not have (cap-drop ALL). The profile is podman's default with chroot allowed outright and nothing else changed. It is GENERATED from the default
// profile on this box (never hand-edited): a podman upgrade changes the default, so a profile older than the default is stale, and readiness says so.
const browserSyscall = "chroot"

// BrowserSeccomp returns podman's default profile (the JSON in def) with the browser's one change made.
func BrowserSeccomp(def []byte) ([]byte, error) {
	var d map[string]any
	if err := json.Unmarshal(def, &d); err != nil {
		return nil, fmt.Errorf("the default seccomp profile is not JSON: %w", err)
	}
	rules, _ := d["syscalls"].([]any)
	if rules == nil {
		return nil, fmt.Errorf("the default seccomp profile has no syscalls list")
	}
	var keep []any
	for _, r := range rules {
		m, _ := r.(map[string]any)
		if m == nil || m["action"] != "SCMP_ACT_ERRNO" {
			keep = append(keep, r)
			continue
		}
		var names []any
		for _, n := range m["names"].([]any) {
			if n != browserSyscall {
				names = append(names, n)
			}
		}
		if len(names) == 0 {
			continue // the whole rule was only about the browser's syscall
		}
		m["names"] = names
		keep = append(keep, m)
	}
	keep = append(keep, map[string]any{"names": []any{browserSyscall}, "action": "SCMP_ACT_ALLOW", "args": []any{}, "comment": "browser: Chromium's own namespace sandbox"})
	d["syscalls"] = keep
	return json.Marshal(d)
}

// DefaultSeccomp is where podman keeps its default profile.
const DefaultSeccomp = "/usr/share/containers/seccomp.json"

// WriteBrowserSeccomp writes the profile for out from the default at defPath, and reports whether the file changed.
func WriteBrowserSeccomp(defPath, out string) (changed bool, err error) {
	def, err := os.ReadFile(defPath)
	if err != nil {
		return false, err
	}
	want, err := BrowserSeccomp(def)
	if err != nil {
		return false, err
	}
	if have, rerr := os.ReadFile(out); rerr == nil && bytes.Equal(have, want) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return false, err
	}
	tmp := out + ".part"
	if err := os.WriteFile(tmp, want, 0o644); err != nil {
		return false, err
	}
	return true, os.Rename(tmp, out)
}

// CheckBrowserSeccomp is nil when the file at path is exactly what the default on this box generates: the readiness probe of a browser env.
func CheckBrowserSeccomp(defPath, path string) error {
	def, err := os.ReadFile(defPath)
	if err != nil {
		return fmt.Errorf("podman's default profile cannot be read: %w", err)
	}
	want, err := BrowserSeccomp(def)
	if err != nil {
		return err
	}
	have, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the profile %s does not exist: %w", path, err)
	}
	if !bytes.Equal(have, want) {
		return fmt.Errorf("the profile %s is not what podman's default profile generates now (podman was updated, or the file was edited)", path)
	}
	return nil
}
