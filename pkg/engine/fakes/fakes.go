// Package fakes holds in-memory stand-ins for the engine's dependencies, for tests that need no podman.
package fakes

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"agent_orchestrator/pkg/contract"
)

// Behaviour says what a fake container does once started.
type Behaviour struct {
	After  time.Duration // how long it runs
	Exit   int
	Result string // result.json content; "" = none
	// HandedIn: Result was recorded while the container ran (submit_result), so a stopped container has it too.
	HandedIn bool
	// Report: the harness's own result.json (stats, stop_reason, final statement); "" = none
	Report string
	// Received: the harness's own /outbox/received.json (what it says it was given); "" = none
	Received string
	OOM      bool
	// Limits and LastCall: the container's limit counters as its harness wrote them, and the last tool call that had started (PAR-231)
	Limits   *contract.LimitCounts
	LastCall string
	// CreatedOnly: Start fails after the container was created and before it started (podman run killed in between): the container stays in
	// status "created" for good and Start returns an error. The next Start of the same name fails with "name in use", like podman.
	CreatedOnly bool
	// ReturnAfter: the container exists and runs, but Start returns only after this long (a `podman run -d` client that comes back late on a loaded box).
	// A cancelled context ends the wait with an error, the container stays (the client was killed, the container is conmon's).
	ReturnAfter time.Duration
}

type ctr struct {
	spec    contract.WakeSpec
	started time.Time
	b       Behaviour
	stopped bool
	created bool  // never started
	done    *Exit // set by Finish/Kill: the container ends now, with this exit
}

// Exit says how a held container ends.
type Exit struct {
	Code   int
	Result string // result.json content; "" = none
	OOM    bool
}

// Launcher is an in-memory launcher. Script picks the behaviour per start; the default is a 0.2 s run, exit 0, verdict pass.
type Launcher struct {
	mu             sync.Mutex
	cs             map[string]*ctr
	starts         map[string]int
	removedRunning []string
	Script         func(s contract.WakeSpec) Behaviour
	// InspectErr, when set, makes Inspect fail (a flaky podman call).
	InspectErr error
	PrepareErr error
	// HeadOf is the commit Prepare says the run is given (WakeSpec.Head); nil = none.
	HeadOf func(s contract.WakeSpec) string
	// PrepareHook and InspectHook run at the top of Prepare and Inspect with no launcher lock held: a test makes one block (a podman call that hangs) or fail.
	PrepareHook func(ctx context.Context, s contract.WakeSpec) error
	InspectHook func(ctx context.Context, name string) error
	// WorkBackHook runs in TakeWorkBack with no launcher lock held: a test makes the take-back of a run's work block, fail or record the moment it happens.
	WorkBackHook func(ctx context.Context, name string) error
	// CreatedHook runs in Start once the container exists and before Start returns: a test changes the world while a start is in flight.
	CreatedHook func(ctx context.Context, s contract.WakeSpec)
	// RemoveHook runs at the top of Remove: a test makes one removal fail (a podman rm that hangs).
	RemoveHook func(ctx context.Context, name string) error
	// StartHook runs at the top of Start, before the container exists, with no launcher lock held: a test makes it block (a podman run that hangs) or fail.
	StartHook func(ctx context.Context, s contract.WakeSpec) error
	// InventoryHook runs at the top of Inventory (the janitor's question) with no launcher lock held: a test makes it fail or panic.
	InventoryHook func(ctx context.Context) error
}

// New returns a launcher.
func New() *Launcher { return &Launcher{cs: map[string]*ctr{}, starts: map[string]int{}} }

func (l *Launcher) Prepare(ctx context.Context, s contract.WakeSpec) (contract.WakeSpec, error) {
	if h := l.PrepareHook; h != nil {
		if err := h(ctx, s); err != nil {
			return s, err
		}
	}
	if l.HeadOf != nil {
		s.Head = l.HeadOf(s)
	}
	return s, l.PrepareErr
}

func (l *Launcher) Start(ctx context.Context, s contract.WakeSpec) error {
	if h := l.StartHook; h != nil {
		if err := h(ctx, s); err != nil {
			return err
		}
	}
	l.mu.Lock()
	l.starts[s.Name]++
	if _, ok := l.cs[s.Name]; ok {
		l.mu.Unlock()
		return fmt.Errorf("name %s is already in use", s.Name)
	}
	b := Behaviour{After: 200 * time.Millisecond, Result: `{"verdict":"pass","summary":"fake run"}`}
	if l.Script != nil {
		b = l.Script(s)
	}
	if b.CreatedOnly {
		l.cs[s.Name] = &ctr{spec: s, started: time.Now(), b: b, created: true}
		l.mu.Unlock()
		return fmt.Errorf("podman run: killed between create and start")
	}
	l.cs[s.Name] = &ctr{spec: s, started: time.Now(), b: b}
	l.mu.Unlock()
	if h := l.CreatedHook; h != nil {
		h(ctx, s)
	}
	if b.ReturnAfter > 0 {
		select {
		case <-time.After(b.ReturnAfter):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Resume starts a container that was created and never started (podman start). Starting one that already runs does nothing.
func (l *Launcher) Resume(ctx context.Context, name string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, ok := l.cs[name]
	if !ok {
		return fmt.Errorf("no container %s", name)
	}
	if !c.created {
		return nil
	}
	l.starts[name]++
	b := Behaviour{After: 200 * time.Millisecond, Result: `{"verdict":"pass","summary":"fake run"}`}
	if l.Script != nil {
		b = l.Script(c.spec)
	}
	c.created, c.started, c.b = false, time.Now(), b
	return nil
}

func (l *Launcher) Inspect(ctx context.Context, name string) (contract.ContainerState, error) {
	if h := l.InspectHook; h != nil {
		if err := h(ctx, name); err != nil {
			return contract.ContainerState{}, err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.InspectErr != nil {
		return contract.ContainerState{}, l.InspectErr
	}
	c, ok := l.cs[name]
	if !ok {
		return contract.ContainerState{}, nil
	}
	if c.created {
		return contract.ContainerState{Exists: true, Status: "created"}, nil
	}
	if c.done != nil && !c.stopped {
		st := contract.ContainerState{Exists: true, Status: "exited", ExitCode: c.done.Code, OOMKilled: c.done.OOM}
		if c.done.Result != "" {
			st.Result = json.RawMessage(c.done.Result)
		}
		return st, nil
	}
	if !c.stopped && time.Since(c.started) < c.b.After {
		return contract.ContainerState{Exists: true, Status: "running"}, nil
	}
	code := c.b.Exit
	if c.stopped {
		code = 143
	}
	st := contract.ContainerState{Exists: true, Status: "exited", ExitCode: code, OOMKilled: c.b.OOM}
	if c.b.Result != "" && (!c.stopped || c.b.HandedIn) {
		st.Result = json.RawMessage(c.b.Result)
	}
	if c.b.Report != "" && !c.stopped {
		st.Report = json.RawMessage(c.b.Report)
	}
	if !c.stopped {
		st.Limits, st.LastCall = c.b.Limits, c.b.LastCall
	}
	if c.b.Received != "" && !c.stopped {
		st.Received = json.RawMessage(c.b.Received)
	}
	return st, nil
}

func (l *Launcher) Stop(ctx context.Context, name string, grace time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c, ok := l.cs[name]; ok {
		c.stopped = true
	}
	return nil
}

func (l *Launcher) Remove(ctx context.Context, name string) error {
	if h := l.RemoveHook; h != nil {
		if err := h(ctx, name); err != nil {
			return err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if c, ok := l.cs[name]; ok && !c.created && c.done == nil && !c.stopped && time.Since(c.started) < c.b.After {
		l.removedRunning = append(l.removedRunning, name) // a test asks: was a live container ever removed
	}
	delete(l.cs, name)
	return nil
}

// RemovedWhileRunning lists the containers that were removed while they still ran (not stopped, not finished): the removal of a live run's container, the thing a launch must never do to a run it does not own.
func (l *Launcher) RemovedWhileRunning() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.removedRunning...)
}

// TakeWorkBack is the take-back of an rw run's work into the project's repository; the fake has no repository, so it only runs the hook.
func (l *Launcher) TakeWorkBack(ctx context.Context, name string) error {
	if h := l.WorkBackHook; h != nil {
		return h(ctx, name)
	}
	return nil
}

func (l *Launcher) Inventory(ctx context.Context) ([]contract.ContainerInfo, error) {
	if h := l.InventoryHook; h != nil {
		if err := h(ctx); err != nil {
			return nil, err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var o []contract.ContainerInfo
	for n, c := range l.cs {
		o = append(o, contract.ContainerInfo{Name: n, RunKey: c.spec.RunKey, Status: "x", Created: c.started})
	}
	return o, nil
}

// Starts counts Start calls per container name: "once" is proved by this, not by history rows.
func (l *Launcher) Starts(name string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.starts[name]
}

// TotalStarts counts Start calls over all names.
func (l *Launcher) TotalStarts() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, v := range l.starts {
		n += v
	}
	return n
}

// Names lists the containers that exist.
func (l *Launcher) Names() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var o []string
	for n := range l.cs {
		o = append(o, n)
	}
	return o
}

// Age pretends a container was started long ago (the janitor leaves young containers alone).
func (l *Launcher) Age(name string, d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c, ok := l.cs[name]; ok {
		c.started = c.started.Add(-d)
	}
}

// Vanish removes a container behind the engine's back (someone ran podman rm).
func (l *Launcher) Vanish(name string) { l.Remove(context.Background(), name) }

// MakeCreated turns a running container into one that was created and never started.
func (l *Launcher) MakeCreated(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c, ok := l.cs[name]; ok {
		c.created = true
	}
}

// Hold is the Behaviour of a container that runs until the test ends it with Finish or Kill: no wall-clock time decides anything.
var Hold = Behaviour{After: 1<<62 - 1}

// Finish ends a held container with this exit (a harness that returned, crashed, hit a cap, ...). It reports whether the container exists and was still running.
func (l *Launcher) Finish(name string, x Exit) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	c, ok := l.cs[name]
	if !ok || c.done != nil || c.stopped || c.created {
		return false
	}
	c.done = &x
	return true
}

// Kill is `podman kill`: the container ends with 137 and no result.
func (l *Launcher) Kill(name string) bool { return l.Finish(name, Exit{Code: 137}) }

// Running lists the containers that exist and have neither been finished nor stopped.
func (l *Launcher) Running() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var o []string
	for n, c := range l.cs {
		if c.done == nil && !c.stopped && !c.created {
			o = append(o, n)
		}
	}
	return o
}

// Exists tells whether a container of this name exists.
func (l *Launcher) Exists(name string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.cs[name]
	return ok
}
