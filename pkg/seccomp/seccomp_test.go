package seccomp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fakeDefault = `{"defaultAction":"SCMP_ACT_ERRNO","syscalls":[{"names":["read","write"],"action":"SCMP_ACT_ALLOW"},{"names":["chroot"],"action":"SCMP_ACT_ERRNO","errnoRet":1},{"names":["chroot","mount"],"action":"SCMP_ACT_ERRNO"},{"names":["chroot"],"action":"SCMP_ACT_ALLOW","includes":{"caps":["CAP_SYS_CHROOT"]}}]}`

// M5.5: the browser profile is podman's default with chroot allowed outright, generated, and a profile that is not what the default generates is stale.
func TestTheBrowserProfileIsTheDefaultWithChrootAllowedAndStaleIsSeen(t *testing.T) {
	d := t.TempDir()
	def, out := filepath.Join(d, "default.json"), filepath.Join(d, "seccomp", "browser.json")
	os.WriteFile(def, []byte(fakeDefault), 0o644)
	if err := CheckBrowserSeccomp(def, out); err == nil {
		t.Fatal("no profile yet: readiness must say so")
	}
	if changed, err := WriteBrowserSeccomp(def, out); err != nil || !changed {
		t.Fatalf("write: %v %v", changed, err)
	}
	if changed, _ := WriteBrowserSeccomp(def, out); changed {
		t.Fatal("writing the same profile again must change nothing")
	}
	if err := CheckBrowserSeccomp(def, out); err != nil {
		t.Fatalf("a fresh profile is not stale: %v", err)
	}
	var p struct {
		Syscalls []struct {
			Names  []string `json:"names"`
			Action string   `json:"action"`
		} `json:"syscalls"`
	}
	b, _ := os.ReadFile(out)
	json.Unmarshal(b, &p)
	var errnoChroot, allowChroot, mountKept bool
	for _, s := range p.Syscalls {
		for _, n := range s.Names {
			switch {
			case n == "chroot" && s.Action == "SCMP_ACT_ERRNO":
				errnoChroot = true
			case n == "chroot" && s.Action == "SCMP_ACT_ALLOW":
				allowChroot = true
			case n == "mount" && s.Action == "SCMP_ACT_ERRNO":
				mountKept = true
			}
		}
	}
	if errnoChroot || !allowChroot || !mountKept {
		t.Fatalf("chroot refused=%v allowed=%v, mount still refused=%v: only chroot may change", errnoChroot, allowChroot, mountKept)
	}
	// podman is updated (its default changes): the file is stale, in words
	os.WriteFile(def, []byte(strings.Replace(fakeDefault, `"read","write"`, `"read","write","newcall"`, 1)), 0o644)
	if err := CheckBrowserSeccomp(def, out); err == nil || !strings.Contains(err.Error(), "not what podman's default") {
		t.Fatalf("a profile older than the default is stale: %v", err)
	}
	os.WriteFile(def, []byte(fakeDefault), 0o644)
	os.WriteFile(out, append(b, ' '), 0o644) // edited by hand
	if err := CheckBrowserSeccomp(def, out); err == nil {
		t.Fatal("a hand-edited profile is stale")
	}
}
