package launcher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// F3: a podman call has a bound that holds. podman starts helpers (conmon, a shell) that keep the output pipe open after podman itself is killed;
// exec.CommandContext alone then waits for the pipe, so the bound never held. The stub is a script that starts a long sleeper and waits on it.
func TestAHungPodmanCallIsEndedAtTheBoundTogetherWithItsChildren(t *testing.T) {
	dir := t.TempDir()
	pidfile := filepath.Join(dir, "sleeper.pid")
	stub := filepath.Join(dir, "podman")
	script := "#!/bin/sh\nsleep 300 &\necho $! > " + pidfile + "\nwait\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &Step{Podman: stub, RunDir: dir}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	done := make(chan error, 1)
	go func() { _, err := s.Inspect(ctx, "ao-x"); done <- err }()
	var err error
	select {
	case err = <-done:
	case <-time.After(4 * time.Second):
		if b, e := os.ReadFile(pidfile); e == nil {
			if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 0 {
				syscall.Kill(pid, syscall.SIGKILL) // let the stuck call go, so the test ends
			}
		}
		t.Fatalf("a call with a 0.5 s bound was still stuck after %s", time.Since(t0))
	}
	if err == nil {
		t.Fatal("a call that was killed at its bound must report an error")
	}
	b, rerr := os.ReadFile(pidfile)
	if rerr != nil {
		t.Fatalf("the stub did not run: %v", rerr)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	time.Sleep(200 * time.Millisecond)
	if runs(pid) {
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("the child of the hung call (pid %d) is still running after the bound", pid)
	}
}

// runs says whether the process is there and has not ended. One that was killed stays listed as a zombie (state Z) until its parent collects it, and in a container whose first process
// collects nothing (the CI job's is `tail`) that is for ever: signal 0 reaches it all the same.
func runs(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	_, after, _ := strings.Cut(string(b), ") ") // "pid (name) S ..."
	return !strings.HasPrefix(after, "Z")
}

// A hung call that is told nothing at all (a plain context with no deadline) is not this package's business; the engine always passes a bound.

// F13: the inventory must know when a container was CREATED. A container that was created and never started (a podman run killed in between) has no start time:
// podman reports StartedAt as the year 1 (-62135596800), the old parser read that as "unknown" and the janitor, which leaves containers of unknown age alone, never
// removed it. The stub answers like podman 5 on the box does (`ps -a --format json`, captured from a real created container).
func TestTheInventoryDatesAContainerThatWasCreatedAndNeverStarted(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "podman")
	script := `#!/bin/sh
case "$*" in
*"--format json"*) cat <<'JSON'
[{"Id":"6eb3a8d7","Image":"localhost/aoci-browser:1","Labels":{"ao.instance":"adv-x","ao.run":"card:abc:p1:n3:g0:a1","io.buildah.version":"1.42.1"},"Names":["ao-card-abc-p1-n3-g0-a1"],"State":"created","Status":"Created","StartedAt":-62135596800,"Created":1793837093},
 {"Id":"7fa","Image":"x","Labels":{"ao.instance":"adv-x","ao.run":"card:def:p1:n3:g0:a1"},"Names":["ao-card-def-p1-n3-g0-a1"],"State":"running","Status":"Up","StartedAt":1793837100,"Created":1793837099}]
JSON
;;
*) echo "ao-card-abc-p1-n3-g0-a1|card:abc:p1:n3:g0:a1|created|-62135596800|x|y";;
esac
`
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s := &Step{Podman: stub, RunDir: dir, Instance: "adv-x"}
	inv, err := s.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(inv) != 2 {
		t.Fatalf("want 2 containers, got %+v", inv)
	}
	if inv[0].Name != "ao-card-abc-p1-n3-g0-a1" || inv[0].Status != "created" || inv[0].RunKey != "card:abc:p1:n3:g0:a1" {
		t.Fatalf("the created container: %+v", inv[0])
	}
	if got := inv[0].Created.Unix(); got != 1793837093 {
		t.Fatalf("a created-and-never-started container has no start time; its creation time is what dates it: got %d", got)
	}
	if got := inv[1].Created.Unix(); got != 1793837099 {
		t.Fatalf("the running container's creation time: %d", got)
	}
}

// Review of the second fix round, finding 1: Inspect says "missing" only when podman says so with its exit code. A warning on stderr, an error text that happens to contain
// "no such file", a socket that is not there and a state this code does not know are each an ERROR (the engine waits), never "missing" and never a guess.
func TestInspectIsMissingOnlyWhenPodmanSaysItDoesNotExist(t *testing.T) {
	cases := []struct {
		name, script string
		missing, err bool
		status       string
	}{
		{"does not exist (exit 1)", `case "$1" in container) exit 1;; esac`, true, false, ""},
		{"exists, stderr warning, state on stdout", `case "$1" in container) exit 0;; inspect) echo "WARN[0000] no such file or directory: cgroup" >&2; echo "running 0 false";; esac`, false, false, "running"},
		{"exists fails with a socket error (exit 125)", `case "$1" in container) echo "Error: unable to connect: no such file or directory" >&2; exit 125;; esac`, false, true, ""},
		{"exists, inspect fails with 'no such file' text", `case "$1" in container) exit 0;; inspect) echo "Error: no such file or directory" >&2; exit 125;; esac`, false, true, ""},
		{"exists, inspect prints something else", `case "$1" in container) exit 0;; inspect) echo "garbage";; esac`, false, true, ""},
		{"initialized is a container made and not started", `case "$1" in container) exit 0;; inspect) echo "initialized 0 false";; esac`, false, false, "created"},
		{"a state nobody knows", `case "$1" in container) exit 0;; inspect) echo "levitating 0 false";; esac`, false, true, ""},
		{"exited 143", `case "$1" in container) exit 0;; inspect) echo "exited 143 false";; esac`, false, false, "exited"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		stub := filepath.Join(dir, "podman")
		os.WriteFile(stub, []byte("#!/bin/sh\n"+c.script+"\n"), 0o755)
		s := &Step{Podman: stub, RunDir: dir}
		st, err := s.Inspect(context.Background(), "ao-x")
		switch {
		case c.err && err == nil:
			t.Errorf("%s: expected an error (unknown answer), got %+v", c.name, st)
		case !c.err && err != nil:
			t.Errorf("%s: unexpected error %v", c.name, err)
		case !c.err && st.Exists == c.missing:
			t.Errorf("%s: Exists=%v, want missing=%v", c.name, st.Exists, c.missing)
		case !c.err && !c.missing && st.Status != c.status:
			t.Errorf("%s: status %q, want %q", c.name, st.Status, c.status)
		}
	}
}

// Something outside the process group of the call (a conmon, a helper in its own session) can hold the output pipe after podman is killed; WaitDelay frees the call anyway.
func TestACallIsFreedWhenSomethingOutsideItsGroupHoldsThePipe(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "podman")
	// setsid puts the sleeper in a session of its own: the group kill does not reach it, and it keeps stdout open
	os.WriteFile(stub, []byte("#!/bin/sh\nsetsid sleep 20 &\nwait\n"), 0o755)
	defer exec.Command("pkill", "-f", "sleep 20").Run()
	s := &Step{Podman: stub, RunDir: dir}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	s.Remove(ctx, "x")
	if d := time.Since(t0); d > 5*time.Second {
		t.Fatalf("the call was held for %s by a helper outside its group; the bound was 0.4 s (a busy server can cause this)", d)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel2()
	t0 = time.Now()
	if _, ierr := s.Inspect(ctx2, "x"); ierr == nil {
		t.Fatal("an inspect cut short at its bound must be an error")
	}
	if d := time.Since(t0); d > 5*time.Second {
		t.Fatalf("inspect was held for %s, its bound was 0.4 s (a busy server can cause this)", d)
	}
}
