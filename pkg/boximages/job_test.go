package boximages

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeUnits is systemd as the Job sees it: systemd-run starts a unit (a second one of the same name is refused in systemd's own raw words) and is-active says so.
type fakeUnits struct {
	mu     sync.Mutex
	active bool
	logf   string
}

func (f *fakeUnits) exec(_ context.Context, name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case name == "systemctl" && len(args) > 1 && args[1] == "is-active":
		if f.active {
			return "active", nil
		}
		return "inactive", os.ErrNotExist
	case name == "systemd-run":
		if f.active {
			return "Failed to start transient service unit: Unit ao-boximages-t.service was already loaded or has a fragment file.", os.ErrExist
		}
		time.Sleep(20 * time.Millisecond) // the winner's build is under way and writes its first line
		f.active = true
		os.WriteFile(f.logf, []byte("building the first image\n"), 0o600)
	}
	return "", nil
}

// Review round 2: a press that loses the race used to delete the running build's status file, truncate its log and then show systemd's raw words. Two presses at once: one starts the
// build, the other gets the plain message, and the running build's log is whole.
func TestTwoPressesAtOnceLeaveTheRunningBuildIntactAndTheLoserGetsPlainWords(t *testing.T) {
	for round := 0; round < 20; round++ {
		dir := t.TempDir()
		fu := &fakeUnits{logf: filepath.Join(dir, "build.log")}
		j := &Job{Dir: dir, Instance: "t", Cmd: []string{"/bin/true"}, Exec: fu.exec}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		gate := make(chan struct{})
		for i := range errs {
			wg.Add(1)
			go func() { defer wg.Done(); <-gate; errs[i] = j.Start(context.Background()) }()
		}
		close(gate)
		wg.Wait()
		var ok, lost int
		for _, e := range errs {
			switch {
			case e == nil:
				ok++
			case e.Error() == "A build is already running.":
				lost++
			default:
				t.Fatalf("round %d: the loser must get the plain message, got %q", round, e)
			}
		}
		if ok != 1 || lost != 1 {
			t.Fatalf("round %d: one press starts the build and one is told, got %v", round, errs)
		}
		if raw, _ := os.ReadFile(fu.logf); !strings.Contains(string(raw), "building the first image") {
			t.Fatalf("round %d: the loser truncated the running build's log: %q", round, raw)
		}
	}
}

// A press while a build runs touches nothing: its status file (the last build's) and log stay, and the words are the plain ones.
func TestAPressWhileABuildRunsTouchesNoFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "status"), []byte("0\n"), 0o600)
	os.WriteFile(filepath.Join(dir, "build.log"), []byte("still going\n"), 0o600)
	fu := &fakeUnits{active: true, logf: filepath.Join(dir, "build.log")}
	j := &Job{Dir: dir, Instance: "t", Cmd: []string{"/bin/true"}, Exec: fu.exec}
	err := j.Start(context.Background())
	if err == nil || err.Error() != "A build is already running." {
		t.Fatalf("the words: %v", err)
	}
	if _, e := os.Stat(filepath.Join(dir, "status")); e != nil {
		t.Fatal("the status file was deleted")
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "build.log")); string(raw) != "still going\n" {
		t.Fatalf("the log was touched: %q", raw)
	}
}
