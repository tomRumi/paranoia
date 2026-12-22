package boximages

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// ErrRunning is the words of a press while a build runs (it is shown to the owner as it stands).
var ErrRunning = errors.New("A build is already running.")

// Job is the build of the box images that the Health page's Build button starts: `ao box-images build` in a transient user unit (systemd-run --user, as the app's own user,
// like an image build of pkg/imagebuild), so it outlives the request and an app restart. Its output goes to <Dir>/build.log and its exit status to <Dir>/status, its last act.
type Job struct {
	Dir      string   // where the log and the status are kept (AO_BUILD_DIR/box-images)
	Instance string   // names the unit: ao-boximages-<instance>
	Cmd      []string // the build's command; nil: this binary's `box-images build --record`
	// Exec runs systemd-run and systemctl; nil: the binaries
	Exec func(ctx context.Context, name string, args ...string) (string, error)
}

// JobState is the last build the button started: none, running, ok or failed, and the end of its log.
type JobState struct {
	State string
	Log   string
}

func (j *Job) unit() string { return "ao-boximages-" + j.Instance }

func (j *Job) run(ctx context.Context, name string, args ...string) (string, error) {
	if j.Exec != nil {
		return j.Exec(ctx, name, args...)
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// Start starts the build unless one is running. The build builds only what is missing or stale. A press while a build runs is ErrRunning and touches nothing: the check and the reset of
// the status and the log happen under one lock (<Dir>/lock, held until the unit is started), so two presses at once cannot both reset what the first build writes.
func (j *Job) Start(ctx context.Context) error {
	if err := os.MkdirAll(j.Dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(j.Dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close() // closing releases the lock
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return ErrRunning // another press is starting a build right now
	}
	if j.Read(ctx).State == "running" {
		return ErrRunning
	}
	logf, status := filepath.Join(j.Dir, "build.log"), filepath.Join(j.Dir, "status")
	os.Remove(status)
	if err := os.WriteFile(logf, nil, 0o600); err != nil {
		return err
	}
	cmd := j.Cmd
	if cmd == nil {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		cmd = []string{self, "box-images", "build", "--record"}
	}
	j.run(ctx, "systemctl", "--user", "reset-failed", j.unit()) // a unit name of an earlier failed build is free again
	// the unit gets the app's database and podman from the app (--setenv=NAME copies the caller's value): --record writes the digests into the environments
	args := []string{"--user", "--quiet", "--collect", "--unit", j.unit(), "--setenv=AO_DSN", "--setenv=PODMAN", "-p", "StandardOutput=append:" + logf, "-p", "StandardError=append:" + logf,
		"--", "/bin/sh", "-c", quote(cmd) + "; echo $? > " + quote([]string{status})}
	if out, err := j.run(ctx, "systemd-run", args...); err != nil {
		return fmt.Errorf("the build did not start: systemd-run: %v: %s", err, out)
	}
	return nil
}

// Read says what the last build is doing: running while its unit is, else what its status file says, none when no build was started.
func (j *Job) Read(ctx context.Context) JobState {
	logb, _ := os.ReadFile(filepath.Join(j.Dir, "build.log"))
	st := JobState{Log: tail(string(logb))}
	if out, _ := j.run(ctx, "systemctl", "--user", "is-active", j.unit()); out == "active" || out == "activating" {
		st.State = "running"
		return st
	}
	raw, err := os.ReadFile(filepath.Join(j.Dir, "status"))
	switch code := strings.TrimSpace(string(raw)); {
	case err != nil && len(logb) == 0:
		st.State = "none"
	case err != nil:
		st.State = "failed" // the unit ended without its status: killed
	case code == "0":
		st.State = "ok"
	default:
		st.State = "failed"
	}
	return st
}

func quote(a []string) string {
	q := make([]string, len(a))
	for i, s := range a {
		q[i] = "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}
