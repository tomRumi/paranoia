package launcher

// The walled container of a sign-in (pkg/service/integrations SignIns): a program the app starts for the owner, with its input and output attached, behind the wall of a run
// (openWall) and nothing else of a run: no project, no grant, no broker socket, no secret, no log of the container, home and /tmp in memory.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"agent_orchestrator/pkg/contract"
)

// SignInBox starts sign-in containers.
type SignInBox struct {
	Walls   *Walls
	Harness func(context.Context) (string, error) // the folder of the Claude harness runs use now
	Image   string                                // python3 and bash
}

const signInPrefix = "ao-signin-"

// Ready says whether a sign-in container can be started: the harness and the image are on this machine.
func (b *SignInBox) Ready(ctx context.Context) error {
	dir, err := b.Harness(ctx)
	if err != nil {
		return fmt.Errorf("no Claude harness is installed (%v)", err)
	}
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("the Claude harness is not at %s", dir)
	}
	if _, err := b.Walls.Pod(ctx, "image", "exists", b.Image); err != nil {
		return fmt.Errorf("the image %s is not built here (Health page, Box images)", b.Image)
	}
	return nil
}

// name is the container and, with netName, its network: the person it is for is part of it, so a leftover still says whose it was.
func signInName(name string, by int64) string {
	return signInPrefix + strconv.FormatInt(by, 10) + "-" + strings.TrimPrefix(name, signInPrefix)
}

func (b *SignInBox) args(name, harness string, env, argv []string) []string {
	w := b.Walls
	a := []string{"run", "--rm", "-i", "--name", name, "--network", w.netName(name), "--label", "ao.signin=" + w.Instance, "--pull", "never", "--log-driver", "none", "--timeout", "660"}
	a = append(a, IsolationFlags("")...)
	a = append(a, LimitFlags(Limits{Memory: "1g", CPUs: "1", Pids: 256})...)
	a = append(a, "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=128m", "--tmpfs", "/home/agent:rw,nosuid,nodev,size=128m,mode=700,U",
		"-v", harness+":/opt/harness:ro", "--workdir", "/home/agent")
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY"} {
		a = append(a, "-e", k+"="+w.proxyURL())
	}
	a = append(a, "-e", "NO_PROXY=127.0.0.1,localhost", "-e", "HOME=/home/agent")
	for _, kv := range env {
		a = append(a, "-e", kv)
	}
	return append(append(a, b.Image), argv...)
}

// SignInProc is the attached program: Read its output, Write its input.
type SignInProc struct {
	in    io.WriteCloser
	out   io.ReadCloser
	cmd   *exec.Cmd
	wait  sync.Once
	exit  int
	err   error
	close sync.Once
	stop  context.CancelFunc
	end   func() error
}

func (p *SignInProc) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *SignInProc) Write(b []byte) (int, error) { return p.in.Write(b) }
func (p *SignInProc) CloseInput() error           { return p.in.Close() }

// Wait is called after the output's end.
func (p *SignInProc) Wait() (int, error) {
	p.wait.Do(func() {
		err := p.cmd.Wait()
		var ee *exec.ExitError
		switch {
		case errors.As(err, &ee):
			p.exit = ee.ExitCode()
		case err != nil:
			p.exit, p.err = -1, err
		}
	})
	return p.exit, p.err
}

// Close ends the program and removes the container, the network and its list.
func (p *SignInProc) Close() error {
	var err error
	p.close.Do(func() {
		p.stop()
		p.Wait()
		err = p.end()
	})
	return err
}

// Start makes the wall with only these hosts (held to the never list first) and starts argv in it.
func (b *SignInBox) Start(ctx context.Context, name string, by int64, hosts, env, argv []string) (*SignInProc, error) {
	w := b.Walls
	name = signInName(name, by)
	harness, err := b.Harness(ctx)
	if err != nil {
		return nil, err
	}
	end := func() error { return b.remove(context.WithoutCancel(ctx), name) }
	fail := func(err error) (*SignInProc, error) {
		return nil, errors.Join(err, end())
	}
	if _, err := w.openWall(ctx, contract.WakeSpec{Name: name, RunKey: name, Instance: w.Instance}, hosts, "sign-in"); err != nil {
		return fail(err)
	}
	run, stop := context.WithCancel(ctx)
	cmd := w.command(run, nil, b.args(name, harness, env, argv))
	p := &SignInProc{cmd: cmd, stop: stop, end: end}
	if p.in, err = cmd.StdinPipe(); err == nil {
		p.out, err = cmd.StdoutPipe()
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		stop()
		return fail(err)
	}
	return p, nil
}

func (b *SignInBox) remove(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if out, err := b.Walls.Pod(ctx, "rm", "-f", "-v", "-t", "0", "--ignore", name); err != nil {
		return fmt.Errorf("remove the sign-in container %s: %v: %s", name, err, out)
	}
	return b.Walls.teardown(ctx, name)
}

// Cleanup removes this instance's sign-in containers and networks, all of them left over when the app starts, and says for whom each was.
func (b *SignInBox) Cleanup(ctx context.Context) ([]int64, error) {
	w := b.Walls
	left := map[string]bool{}
	cs, _, err := w.podRC(ctx, "ps", "-a", "--filter", "label=ao.signin="+w.Instance, "--format", "{{.Names}}")
	if err != nil {
		return nil, err
	}
	ns, _, err := w.podRC(ctx, "network", "ls", "--filter", "label=ao.instance="+w.Instance, "--format", "{{.Name}}")
	if err != nil {
		return nil, err
	}
	for _, n := range strings.Fields(cs) {
		left[n] = true
	}
	for _, n := range strings.Fields(ns) {
		if name, ok := strings.CutPrefix(n, "aonet-"); ok && strings.HasPrefix(name, signInPrefix) {
			left[name] = true
		}
	}
	var who []int64
	var errs []error
	for name := range left {
		by, _, _ := strings.Cut(strings.TrimPrefix(name, signInPrefix), "-")
		if err := b.remove(ctx, name); err != nil {
			errs = append(errs, err)
		} else if id, err := strconv.ParseInt(by, 10, 64); err == nil {
			who = append(who, id)
		}
	}
	return who, errors.Join(errs...)
}
