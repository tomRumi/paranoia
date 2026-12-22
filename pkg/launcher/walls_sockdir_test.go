package launcher

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The directory of a run's socket has the group bits rwx whatever the umask: they are the ACL mask in production, and a mask of --- hides the broker's entry in the directory's
// default ACL (bind: permission denied, found on the deployed instance).
func TestTheSocketDirectoryLetsAnACLEntryThrough(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	d := filepath.Join(t.TempDir(), "run", "ao-card-x")
	if err := makeSocketDir(d); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(d)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o770 {
		t.Fatalf("mode %o: want 770 (group rwx is the ACL mask; others have nothing)", got)
	}
}
