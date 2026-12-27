// Package schedule is the loop that fires the deputy-owner's scheduled tasks (pkg/domain/schedules, pkg/service/schedules). Paranoia has no scheduler of its own; this is the one. Each
// tick claims the schedules that are due (the store moves their next run in the same transaction, so a restart or a second process never fires one twice, and a window missed for days
// is one firing), and fires each as a turn of the deputy-owner in the schedule's own chat (pkg/chat Fire): its runs and answers are in the chat session list, and the run machinery is
// the chat's. The outcome is written on the schedule; a run that fails twice in a row also raises the owner's alert.
package schedule

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agent_orchestrator/pkg/chat"
	dom "agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/richtext"
)

// NoteLen is how much of an answer is kept on the schedule as its last outcome (the whole answer is in its chat).
const NoteLen = 300

// FailuresBeforeAlert is how many runs in a row must fail before the owner is alerted: one failure is on the schedule's line, two is something to look at.
const FailuresBeforeAlert = 2

// DefaultCap is how many scheduled runs go on at once: the box is small, and a run is a container.
const DefaultCap = 2

// Firer runs one turn of a chat to its end (*chat.Chats).
type Firer interface {
	Fire(ctx context.Context, chatID, by int64, key, text string) (chat.Result, error)
}

// Loop fires the schedules. Cap is how many runs go at once (zero: DefaultCap).
type Loop struct {
	Q      dom.Queue
	F      Firer
	Alerts ops.Alerts // nil: no alerts
	// Duty runs a schedule the app carries out itself (Claimed.Duty), in place of a turn with its prompt; nil: such a schedule fails.
	Duty func(ctx context.Context, c dom.Claimed) dom.Result
	// Facts is what goes under the prompt of the weekly review (pkg/review Message); nil or failing: the review does not run.
	Facts func(ctx context.Context, c dom.Claimed) (string, error)
	Now   func() time.Time
	Cap   int
	// Unattended is the owner's rule for a run nobody watches (pkg/deputy Checks.Unattended: the switch allow_unattended_oauth, or a provider that is not an OAuth subscription). A scheduled
	// run is unattended, so it fires only when this says yes; no rule wired is no.
	Unattended func(context.Context) (bool, error)
	// Paused is the owner's Pause switch: while it is on nothing is claimed, so a due task stays due and no failure is counted.
	Paused func(context.Context) bool

	busy atomic.Int64
	wg   sync.WaitGroup
}

func (l *Loop) cap() int {
	if l.Cap > 0 {
		return l.Cap
	}
	return DefaultCap
}

// Tick claims the schedules that are due, as many as there are free places, and starts each in the background. It returns how many it started. A due schedule that finds no place is not
// claimed: it stays due and the next tick takes it.
func (l *Loop) Tick(ctx context.Context) (int, error) {
	free := l.cap() - int(l.busy.Load())
	if free < 1 || l.Paused != nil && l.Paused(ctx) {
		return 0, nil
	}
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	got, err := l.Q.Claim(ctx, now.UTC(), free)
	if err != nil {
		return 0, err
	}
	for _, c := range got {
		l.busy.Add(1)
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			defer l.busy.Add(-1)
			l.fire(ctx, c)
		}()
	}
	return len(got), nil
}

// Wait waits for the runs in flight (the app stopping, tests).
func (l *Loop) Wait() { l.wg.Wait() }

// Watch ticks every so often until the context ends.
func (l *Loop) Watch(ctx context.Context, every time.Duration) {
	for {
		if _, err := l.Tick(ctx); err != nil && ctx.Err() == nil {
			log.Printf("schedule: tick: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// fire runs one claimed schedule and writes how it ended on it. The write is not cut by the app stopping: the run it describes is already over or is the next start's to end.
func (l *Loop) fire(ctx context.Context, c dom.Claimed) {
	res := dom.Result{Status: dom.Failed, Note: c.Cannot}
	if c.Cannot == "" {
		res.Note = l.refusal(ctx)
	}
	switch {
	case c.Cannot != "" || res.Note != "":
	case c.Duty == dom.DutyMemory && l.Duty == nil:
		res.Note = "not run: this app does not carry out this task"
	case c.Duty == dom.DutyMemory:
		res = l.Duty(ctx, c)
		res.Note = clip(richtext.Line(res.Note))
	default:
		res = l.turn(ctx, c)
	}
	bg := context.WithoutCancel(ctx)
	f, err := l.Q.Finish(bg, c.ID, res)
	if err != nil {
		log.Printf("schedule: %s: the outcome could not be written: %v", c.Name, err)
		return
	}
	l.alert(bg, c.ID, f, res)
}

// turn fires the task as a turn of the deputy-owner in its chat.
func (l *Loop) turn(ctx context.Context, c dom.Claimed) dom.Result {
	text := c.Prompt
	if c.Duty == dom.DutyReview {
		if l.Facts == nil {
			return dom.Result{Status: dom.Failed, Note: "not run: this app cannot measure the runs for the review"}
		}
		facts, err := l.Facts(ctx, c)
		if err != nil {
			return dom.Result{Status: dom.Failed, Note: "not run: what the runs show could not be read: " + err.Error()}
		}
		text += "\n\n" + facts
	}
	key := fmt.Sprintf("schedule:%d:%d", c.ID, c.Due.Unix())
	r, err := l.F.Fire(ctx, c.ChatID, c.By, key, text)
	switch {
	case errors.Is(err, chat.ErrFired):
		return dom.Result{Status: dom.Interrupted, Note: "this moment was started before; it is not started again"}
	case err != nil:
		return dom.Result{Status: dom.Failed, Note: "could not start: " + err.Error()}
	}
	return dom.Result{Status: r.Status, Note: clip(richtext.Line(r.Note)), RunID: r.RunID}
}

// refusal is why an unattended run may not start now, in words for the schedule's line; "" when it may. A rule that cannot be read refuses (fail closed, as a check does).
func (l *Loop) refusal(ctx context.Context) string {
	var ok bool
	var err error
	if l.Unattended != nil {
		ok, err = l.Unattended(ctx)
	}
	switch {
	case err != nil:
		return "not run: it could not be read whether unattended runs are allowed (" + err.Error() + "); it runs at its next time once that can be read"
	case !ok:
		return "not run: the deputy-owner is on a subscription (OAuth) and allow_unattended_oauth is off; turn it on under Settings, Deputy-owner, and it runs at its next time"
	}
	return ""
}

// alert raises the owner's alert at the second failure in a row, and clears it at the next success.
func (l *Loop) alert(ctx context.Context, id int64, f dom.Finished, res dom.Result) {
	if l.Alerts == nil {
		return
	}
	var err error
	switch {
	case res.Status == dom.Failed && f.Streak >= FailuresBeforeAlert:
		err = l.Alerts.Raise(ctx, 0, dom.AlertKey(id), fmt.Sprintf("The scheduled task %q failed %d times in a row. Last time: %s", f.Name, f.Streak, res.Note), "schedule_failed")
	case res.Status == dom.OK:
		err = l.Alerts.Resolve(ctx, dom.AlertKey(id))
	}
	if err != nil {
		log.Printf("schedule: %s: the alert could not be written: %v", f.Name, err)
	}
}

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > NoteLen {
		return string(r[:NoteLen]) + "…"
	}
	return s
}
