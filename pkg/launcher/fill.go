package launcher

// The fill of a shared build cache (PAR-180): a container only Paranoia starts, under the walls and limits of a run, with the project's files read-only, empty folders to fill
// and no secret, tool server or agent's file.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
)

// A fill is labelled with its instance here, never ao.instance: the run janitor would end it as a lost run.
const fillLabel = "ao.fill"

// FillSpec is one fill: Work is a checkout of main, Scratch an empty /state, Base/<i> the empty folder mounted at Folders[i].
type FillSpec struct {
	ID                  int64
	Image, Command      string
	Work, Scratch, Base string
	Folders, Hosts      []string
	Limits              Limits
	Instance            string
	Timeout             time.Duration
}

// name carries the instance: a second Paranoia under the same user numbers its fills the same way.
func (s FillSpec) name() string { return "aofill-" + s.Instance + "-" + strconv.FormatInt(s.ID, 10) }

// fillArgs is the argv every container of a fill shares; net is "none" or the fill's own network.
func (w *Walls) fillArgs(s FillSpec, name, net string, timeout time.Duration) []string {
	run := RunSpec{SeccompProfile: "", Limits: s.Limits}
	a := []string{"run", "--rm", "--name", name, "--label", fillLabel + "=" + s.Instance, "--timeout", strconv.Itoa(int(timeout.Seconds()))}
	a = append(a, run.isolationFlags()...)
	a = append(a, run.limitFlags()...)
	a = append(a, "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=512m", "--tmpfs", "/home/agent:rw,nosuid,nodev,size=256m,mode=700,U", "--network", net)
	return a
}

// FillArgs is the fill container's argv (without "podman").
func (w *Walls) FillArgs(s FillSpec, net string) []string {
	a := w.fillArgs(s, s.name(), net, s.Timeout)
	if net != "none" {
		for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY"} {
			a = append(a, "-e", k+"="+w.proxyURL())
		}
		a = append(a, "-e", "NO_PROXY=127.0.0.1,localhost")
	}
	a = append(a, "-v", s.Work+":/work:ro", "-v", s.Scratch+":/state:rw")
	for i, f := range s.Folders {
		a = append(a, "-v", filepath.Join(s.Base, strconv.Itoa(i))+":"+f+":rw")
	}
	return append(a, "--entrypoint", "sh", s.Image, "-c", s.Command)
}

// Fill runs the fill command and waits for it. Its network is a run's: its own, the egress proxy, the project's allowed hosts.
func (w *Walls) Fill(ctx context.Context, s FillSpec) (err error) {
	sp := contract.WakeSpec{Name: s.name(), RunKey: s.name(), Instance: s.Instance}
	if _, err := w.openWall(ctx, sp, s.Hosts, "cache fill"); err != nil {
		return fmt.Errorf("the network of the fill: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	defer func() {
		end, stop := context.WithTimeout(context.Background(), time.Minute)
		defer stop()
		w.Pod(end, "rm", "-f", "-v", "-i", "-t", "0", s.name())
		if terr := w.teardown(end, s.name()); err == nil {
			err = terr
		}
	}()
	out := &tail{max: 2000}
	cmd := w.command(ctx, nil, w.FillArgs(s, w.netName(s.name())))
	cmd.Stdout, cmd.Stderr = out, out
	start := time.Now()
	err = cmd.Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) || time.Since(start) >= s.Timeout {
		return fmt.Errorf("the fill was stopped after its time limit of %d minutes", int(s.Timeout.Minutes()))
	}
	return fmt.Errorf("the fill command failed (%v): %s", err, strings.TrimSpace(string(out.b)))
}

// Probe mounts the fresh base as a run does, writes into each folder and reads it back. A base podman cannot layer, or one the write reaches, is never published.
func (w *Walls) Probe(ctx context.Context, s FillSpec) error {
	const mark = ".ao-probe"
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	a := w.fillArgs(s, s.name()+"-probe", "none", 2*time.Minute)
	a = append(a, "-v", s.Scratch+":/state:rw")
	script := "set -e"
	for i, f := range s.Folders {
		layer := filepath.Join(s.Scratch, "probe", strconv.Itoa(i))
		for _, d := range []string{"upper", "work"} {
			if err := os.MkdirAll(filepath.Join(layer, d), 0o700); err != nil {
				return err
			}
		}
		a = append(a, overlayFlag(CacheMount{Base: filepath.Join(s.Base, strconv.Itoa(i)), Target: f, Upper: filepath.Join(layer, "upper"), Work: filepath.Join(layer, "work")})...)
		q := "'" + strings.ReplaceAll(f, "'", `'\''`) + "'/" + mark
		script += "; echo ok > " + q + "; grep -q ok " + q
	}
	a = append(a, "--entrypoint", "sh", s.Image, "-c", script)
	if out, err := w.Pod(ctx, a...); err != nil {
		return fmt.Errorf("a run could not mount the base: %v: %s", err, out)
	}
	for i := range s.Folders {
		if _, err := os.Lstat(filepath.Join(s.Base, strconv.Itoa(i), mark)); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("a write through the layer reached the base, so the base is not used (%v)", err)
		}
	}
	return nil
}

// RemoveFills ends every fill container of this instance and its network: a fill the app did not see end (a restart) is never published.
func (w *Walls) RemoveFills(ctx context.Context) error {
	out, err := w.Pod(ctx, "ps", "-a", "--filter", "label="+fillLabel+"="+w.Instance, "--format", "{{.Names}}")
	if err != nil {
		return fmt.Errorf("podman ps: %v: %s", err, out)
	}
	for _, n := range strings.Fields(out) {
		if o, err := w.Pod(ctx, "rm", "-f", "-v", "-i", "-t", "0", n); err != nil {
			return fmt.Errorf("removing the fill container %s: %v: %s", n, err, o)
		}
		if err := w.teardown(ctx, strings.TrimSuffix(n, "-probe")); err != nil {
			return err
		}
	}
	return nil
}

// tail keeps the last max bytes written to it.
type tail struct {
	b   []byte
	max int
}

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}
