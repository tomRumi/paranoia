// Package launcher runs the engine's containers with podman. Step is the podman base every launch builds on (bounded podman calls, a run's directories, inspect, stop, remove,
// inventory); Walls (walls.go) is the product's launcher: per-run networks, the egress proxy, seccomp and the broker's socket (design 6.2, 6.3). A launcher that runs a fake
// harness with no walls for the tests is pkg/launcher/fakes, which the product binary does not import.
package launcher

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"agent_orchestrator/pkg/agentfs"
	"agent_orchestrator/pkg/boximages"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/pkg/ready"
)

// Step implements engine.Launcher with the podman CLI.
type Step struct {
	Podman string // default "podman"
	RunDir string // per-run directories live here: <RunDir>/<container name>/{config,outbox,state,inbox,work}
	// Instance restricts Inventory to containers labelled ao.instance=<Instance> (several engines may share a box). Empty: every labelled container.
	Instance string
	// Render returns the files a harness is given for a run, by path under the run's directory (config/role.json, config/role.md, inbox/ready.md, inbox/history.md, inbox/msg.json;
	// pkg/render). A test double supplies a fake harness's files the same way. It is called by Walls.Prepare after the broker has opened the run's grant, because ready.md says what the grant gives.
	Render func(context.Context, contract.WakeSpec) (map[string][]byte, error)
}

// Pod runs one podman command and ends it when ctx ends, whatever it has started. The caller's context is the bound: a podman that hangs is killed at
// the deadline together with the helpers it started in its process group (they hold the output pipe, and Output would wait for them), and WaitDelay
// frees the call even if something outside the group still holds the pipe. A container that `podman run -d` already handed to conmon is not in this
// group (conmon starts its own session), so killing a late client never kills a container.
func (s *Step) Pod(ctx context.Context, args ...string) (string, error) {
	return s.podEnv(ctx, nil, args...)
}

// podEnv is Pod with extra environment variables for the podman client ("NAME=value"). A secret travels this way: `-e NAME` in the argv takes its value from here, so the
// value is never on an argv (review F9).
func (s *Step) podEnv(ctx context.Context, env []string, args ...string) (string, error) {
	out, err := s.command(ctx, env, args).CombinedOutput()
	if cerr := ctx.Err(); cerr != nil && err != nil {
		err = fmt.Errorf("%w (%v)", cerr, err)
	}
	return strings.TrimSpace(string(out)), err
}

// command is the one place a podman call is built: the binary, the extra environment, and the bound (Pod's comment): the call and everything it started are killed when ctx ends.
func (s *Step) command(ctx context.Context, env []string, args []string) *exec.Cmd {
	p := s.Podman
	if p == "" {
		p = "podman"
	}
	cmd := exec.CommandContext(ctx, p, args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	if !naive.On("podmanbound") { // A10: the old call: only podman itself is killed at the deadline, and the call waits for every holder of the pipe
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = time.Second
	}
	return cmd
}

// Command is a podman call that is not run yet, under Pod's bound: it and everything it started are killed when ctx ends.
func (s *Step) Command(ctx context.Context, args ...string) *exec.Cmd {
	return s.command(ctx, nil, args)
}

func (s *Step) Dir(name string) string { return filepath.Join(s.RunDir, name) }

// runImageMissing is the finding for a run whose environment's image is not on this box: a box image (the system's environments) is built on the Health page, any other on the
// project's Environment page (its image is built or pinned there). It does not come back by itself, so the card Blocks with a link to that page.
func runImageMissing(sp contract.WakeSpec) *ready.ProblemError {
	p := ready.Problem{Code: "image_missing", Class: ready.Configuration}
	if boximages.Has(sp.Image) {
		p.Fix = &ready.Fix{Href: boximages.Fix, Label: "Open Box images"}
		p.Text = "The image " + sp.Image + " of this run's environment is not built on this machine. Build it on the Health page, under Box images, then Re-run."
	} else {
		p.Fix = &ready.Fix{Href: "/projects/" + sp.Project + "/environment/image", Label: "Open the image"}
		p.Text = "The image " + sp.Image + " of this run's environment is not on this machine. Build it or pin another on the project's Environment page, under Image, then Re-run."
	}
	if sp.Project == "" && sp.CardKey == "" { // a chat or a check: there is no card to Re-run and may be no project page
		p.Text = strings.Replace(p.Text, "then Re-run.", "then try again.", 1)
		if sp.Project == "" && !boximages.Has(sp.Image) {
			p.Fix = nil
		}
	}
	return &ready.ProblemError{Problem: p}
}

// Prepare checks that the image is already on the box (a pull inside a transition could hang the card, G4, so images are pulled beforehand: deploy does it) and makes the run's
// directories. The launcher maps the container to the engine's own uid (keep-id), so nobody else needs them (0700). What the harness is given to read is written by writeRendered. A test double whose container user is not mapped widens them (fakes.StepRunner).
func (s *Step) Prepare(ctx context.Context, sp contract.WakeSpec) (contract.WakeSpec, error) {
	if _, err := s.Pod(ctx, "image", "exists", sp.Image); err != nil {
		return sp, runImageMissing(sp)
	}
	d, ws := s.Dir(sp.Name), s.Workspace(sp)
	dirs := []string{filepath.Join(d, "config"), filepath.Join(d, "outbox"), filepath.Join(d, "inbox"), filepath.Join(ws, "work")}
	if sp.ScratchVolume == "" { // a run with a scratch volume has no state directory on the host: the volume is its /state
		dirs = append(dirs, filepath.Join(ws, "state"))
	} else if err := s.EnsureScratchVolume(ctx, sp.ScratchVolume); err != nil {
		return sp, err
	}
	for _, p := range dirs {
		if err := os.MkdirAll(p, 0o700); err != nil {
			return sp, err
		}
		os.Chmod(p, 0o700)
	}
	if sp.Verb == "deliver" && ((sp.ScratchVolume == "" && !hasSession(ws)) || (sp.ScratchVolume != "" && !s.volumeHasSession(ctx, sp.ScratchVolume))) {
		sp.Verb = "start" // a continuation needs a session to continue (the harness answers exit 10 to `deliver` without one, and a Re-run would meet it again and again)
	}
	return sp, nil
}

// writeRendered puts the rendered files into the run's directory, each in place. A path that leaves the directories a run has is a bug of the renderer and is refused.
func (s *Step) writeRendered(ctx context.Context, sp contract.WakeSpec) error {
	if s.Render == nil {
		return nil
	}
	files, err := s.Render(ctx, sp)
	if err != nil {
		return err
	}
	for rel, b := range files {
		d := filepath.Dir(rel)
		if d != "config" && d != "inbox" && d != "inbox/attachments" { // attachments: the pictures of a chat turn (pkg/render)
			return fmt.Errorf("render: %q is not a file of /config, /inbox or /inbox/attachments", rel)
		}
		if err := os.MkdirAll(filepath.Join(s.Dir(sp.Name), d), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(s.Dir(sp.Name), rel), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

// Workspace is the directory of one agent's work on one card (design 6.1, agreement 13: a directory per agent per card until Done). Its /state (the session) and /work (the files) are
// the same for every run of that agent on that card: a retry, a Re-run, a send-back round and an answer all continue where the last run stopped. What belongs to one run alone
// (config, inbox, outbox, the socket) stays in the run's own directory. A spec with no card or agent (a probe) gets a private one.
func (s *Step) Workspace(sp contract.WakeSpec) string {
	if sp.CardUID == "" || sp.Agent == "" {
		return s.Dir(sp.Name)
	}
	return filepath.Join(s.RunDir, WorkspaceName(sp.CardUID, sp.Agent))
}

// WorkspaceName is the directory name of an agent's workspace for a card (under the run directory): the one definition the launcher and the trash sweep share.
func WorkspaceName(cardUID, agent string) string {
	return "ws-" + unsafeName.ReplaceAllString(cardUID, "_") + "-" + unsafeName.ReplaceAllString(agent, "_")
}

// hasSession says whether the agent's /state holds a session id. /state is written by the agent, so it is read through agentfs (design 6.7): a link out of it, a pipe or a huge file is no session.
func hasSession(workspace string) bool {
	tree, err := agentfs.Open(filepath.Join(workspace, "state"))
	if err != nil {
		return false
	}
	defer tree.Close()
	b, err := tree.ReadFile("session", 4096)
	return err == nil && len(strings.TrimSpace(string(b))) > 0
}

// Resume starts a container that was created and never started. `podman start` on one that is already starting or running does nothing.
func (s *Step) Resume(ctx context.Context, name string) error {
	if out, err := s.Pod(ctx, "start", name); err != nil {
		return fmt.Errorf("podman start: %v: %s", err, out)
	}
	return nil
}

// podRC runs one podman command with the same bound as Pod and returns its STDOUT alone (a warning on stderr is not part of an answer), its exit code, and an error only when the
// command could not be run or was cut short (code -1).
func (s *Step) podRC(ctx context.Context, args ...string) (string, int, error) {
	out, err := s.command(ctx, nil, args).Output()
	if cerr := ctx.Err(); cerr != nil {
		return "", -1, cerr
	}
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return string(out), ee.ExitCode(), nil
		}
		return "", -1, err
	}
	return string(out), 0, nil
}

// Inspect answers from podman only when podman answers authoritatively. `podman container exists` has three exit codes by contract: 0 it exists, 1 it does not, anything else
// (125, a killed call, a socket that is not there) is "I could not tell". Only 1 is "missing"; the others are an error the engine waits on. The state is then read from stdout
// alone, and a status or a shape this code does not know is an error too, never a guess (review of the second fix round: a warning merged into the output, an error text containing
// "no such file", and a container in state `initialized` each destroyed a healthy run).
//
// Where the typed result of an exited run comes from is the launcher's one decision (Walls.Inspect): this gives the state and the harness's own report, never a verdict.
func (s *Step) Inspect(ctx context.Context, name string) (contract.ContainerState, error) {
	if naive.On("inspect") { // A10: any failure of the call reads as "no such container" (G3)
		if _, rc, err := s.podRC(ctx, "container", "exists", name); err != nil || rc != 0 {
			return contract.ContainerState{}, nil
		}
	} else {
		_, rc, err := s.podRC(ctx, "container", "exists", name)
		switch {
		case err != nil:
			return contract.ContainerState{}, fmt.Errorf("podman container exists %s: %v", name, err)
		case rc == 1:
			return contract.ContainerState{}, nil
		case rc != 0:
			return contract.ContainerState{}, fmt.Errorf("podman container exists %s: exit %d", name, rc)
		}
	}
	out, rc, err := s.podRC(ctx, "inspect", name, "--format", "{{.State.Status}} {{.State.ExitCode}} {{.State.OOMKilled}}")
	f := strings.Fields(out)
	if err != nil || rc != 0 || len(f) != 3 {
		if naive.On("inspect") {
			return contract.ContainerState{}, nil
		}
		return contract.ContainerState{}, fmt.Errorf("podman inspect %s: no usable answer (exit %d, %q, %v)", name, rc, strings.TrimSpace(out), err)
	}
	code, cerr := strconv.Atoi(f[1])
	if cerr != nil {
		return contract.ContainerState{}, fmt.Errorf("podman inspect %s: exit code %q is not a number", name, f[1])
	}
	st := contract.ContainerState{Exists: true, Status: f[0], ExitCode: code, OOMKilled: f[2] == "true"}
	switch f[0] {
	case "running", "created", "paused", "stopping":
	case "initialized", "configured":
		st.Status = "created" // made but not started: the same thing to the engine (replaced after the start grace)
	case "removing":
		st.Status = "stopping"
	case "exited", "stopped", "dead":
		st.Status = "exited"
		st.Report = s.result(name) // the harness's own report, read through agentfs (the outbox is the agent's)
		st.Received = s.outboxJSON(name, "received.json", environment.MaxReceived)
		st.Limits = s.limits(name)
		if st.ExitCode != 0 || st.OOMKilled {
			st.LastCall = s.lastCall(name)
		}
	default:
		return contract.ContainerState{}, fmt.Errorf("podman inspect %s: a state this engine does not know: %q", name, f[0])
	}
	return st, nil
}

// ResultMax is the largest result.json the host reads: it is a typed verdict, not a log (a bigger one is read as no result, which the engine reports in words).
const ResultMax = 1 << 20

// result reads the run's result.json through agentfs (design 6.7): the outbox is written by the agent, so a symlink out of it, a FIFO or a huge file must not be followed, hung on or loaded.
func (s *Step) result(name string) json.RawMessage {
	if naive.On("resultraw") { // M2.4 rail: the old read, which follows a symlink out of the outbox (rawresult_on.go, built only with -tags breakfixture)
		return rawResult(filepath.Join(s.Dir(name), "outbox", "result.json"))
	}
	return s.outboxJSON(name, "result.json", ResultMax)
}

// limitsMax and eventsTail bound what is read of the two files a limit is told from.
const limitsMax, eventsTail = 4 << 10, 64 << 10

// limits reads the harness's limit counters: whole numbers only, anything else is "not known".
func (s *Step) limits(name string) *contract.LimitCounts {
	b := s.outboxJSON(name, "limits.json", limitsMax)
	var c contract.LimitCounts
	if b == nil || json.Unmarshal(b, &c) != nil {
		return nil
	}
	return &c
}

// startedCall is the form of a tool line that starts a call ("Bash {…}"); the lines that end one ("result ok", "shell failed") are of the same kind and are not calls. "helper: " marks a helper's line.
var startedCall = regexp.MustCompile(`^(helper: )?[^\s{]+ \{`)

// lastCall is the text of the last tool call the run's event log shows as started, "" when there is none.
func (s *Step) lastCall(name string) string {
	tree, err := agentfs.Open(filepath.Join(s.Dir(name), "outbox"))
	if err != nil {
		return ""
	}
	defer tree.Close()
	b, err := tree.Tail("events.jsonl", eventsTail)
	if err != nil {
		return ""
	}
	lines := bytes.Split(b, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		var l struct{ Kind, Text string }
		if json.Unmarshal(lines[i], &l) == nil && l.Kind == "tool" && startedCall.MatchString(l.Text) {
			return l.Text
		}
	}
	return ""
}

// outboxJSON reads one more JSON file of the harness from the outbox the way result reads result.json: through agentfs, bounded, and only when it is JSON.
func (s *Step) outboxJSON(name, file string, limit int64) json.RawMessage {
	tree, err := agentfs.Open(filepath.Join(s.Dir(name), "outbox"))
	if err != nil {
		return nil
	}
	defer tree.Close()
	b, err := tree.ReadFile(file, limit)
	if err != nil || !json.Valid(b) {
		return nil
	}
	return b
}

func (s *Step) Stop(ctx context.Context, name string, grace time.Duration) error {
	_, err := s.Pod(ctx, "stop", "-t", strconv.Itoa(int(grace.Seconds())), name)
	return err
}

// Remove takes the container's anonymous volumes with it (-v, podman-rm(1)): an image that declares VOLUME gets one per container, and `rm` alone keeps it, with one of podman's
// lock slots, until podman cannot start a container any more (the CI box, 2026-11-11: 1992 volumes). Every removal in the product goes through here or through ready.go; ci/gates/podman-rm-volumes.sh holds it.
func (s *Step) Remove(ctx context.Context, name string) error {
	_, err := s.Pod(ctx, "rm", "-f", "-v", "-t", "0", name)
	return err
}

// Inventory lists the containers that carry our label. It asks for JSON: `Created` (unix seconds) is the one time every container has. StartedAt is the year 1 for a
// container that was created and never started, which the old format string read as "unknown age": the janitor leaves such containers alone, so a created orphan
// stayed for ever (review F13).
// TakeWorkBack: a bare Step keeps no project repository, so a run's /work is scratch and there is nothing to take back.
func (s *Step) TakeWorkBack(ctx context.Context, name string) error { return nil }

func (s *Step) Inventory(ctx context.Context) ([]contract.ContainerInfo, error) {
	label := "label=ao.instance"
	if s.Instance != "" {
		label += "=" + s.Instance
	}
	out, err := s.Pod(ctx, "ps", "-a", "--filter", label, "--format", "json")
	if err != nil {
		return nil, fmt.Errorf("podman ps: %v: %s", err, out)
	}
	var rows []struct {
		Names   []string
		Labels  map[string]string
		State   string
		Created int64
	}
	if out = strings.TrimSpace(out); out != "" && out != "null" {
		if err := json.Unmarshal([]byte(out), &rows); err != nil {
			return nil, fmt.Errorf("podman ps: cannot read its JSON: %v", err)
		}
	}
	var o []contract.ContainerInfo
	for _, r := range rows {
		if len(r.Names) == 0 {
			continue
		}
		ci := contract.ContainerInfo{Name: r.Names[0], RunKey: r.Labels["ao.run"], Status: r.State}
		if r.Created > 0 {
			ci.Created = time.Unix(r.Created, 0)
		}
		o = append(o, ci)
	}
	return o, nil
}
