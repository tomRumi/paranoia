package schedule_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	dom "agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/schedule"
)

// queue is a Queue over a list: it hands out what is due once, and counts failures in a row as the store does.
type queue struct {
	mu      sync.Mutex
	due     []dom.Claimed
	streak  map[int64]int
	results map[int64][]dom.Result
	limits  []int
}

func (q *queue) Claim(_ context.Context, _ time.Time, max int) ([]dom.Claimed, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.limits = append(q.limits, max)
	n := min(max, len(q.due))
	out := q.due[:n]
	q.due = q.due[n:]
	return out, nil
}

func (q *queue) Due(context.Context, time.Time) (bool, error) { return false, nil }

func (q *queue) Finish(_ context.Context, id int64, r dom.Result) (dom.Finished, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch r.Status {
	case dom.Failed:
		q.streak[id]++
	case dom.OK:
		q.streak[id] = 0
	}
	q.results[id] = append(q.results[id], r)
	return dom.Finished{Name: "task", Streak: q.streak[id]}, nil
}

func (q *queue) Recover(context.Context) (int, error) { return 0, nil }

type firer struct {
	mu    sync.Mutex
	keys  []string
	texts []string
	res   func(n int) (chat.Result, error)
}

func (f *firer) Fire(_ context.Context, chatID, by int64, key, text string) (chat.Result, error) {
	f.mu.Lock()
	f.keys = append(f.keys, key)
	f.texts = append(f.texts, text)
	n := len(f.keys)
	f.mu.Unlock()
	return f.res(n)
}

type alerts struct {
	mu     sync.Mutex
	raised []string
	gone   []string
}

func (a *alerts) Raise(_ context.Context, _ int64, key, text, cause string) error {
	a.mu.Lock()
	a.raised = append(a.raised, key+"|"+cause+"|"+text)
	a.mu.Unlock()
	return nil
}
func (a *alerts) Resolve(_ context.Context, key string) error {
	a.mu.Lock()
	a.gone = append(a.gone, key)
	a.mu.Unlock()
	return nil
}
func (a *alerts) List(context.Context) ([]ops.Alert, error) { return nil, nil }
func (a *alerts) Ack(context.Context, int64, string) error  { return nil }

func claimed(id int64) dom.Claimed {
	return dom.Claimed{ID: id, Name: "task", Prompt: "Do the task.", By: 7, ChatID: 100 + id, Due: time.Unix(1_800_000_000, 0)}
}

func newLoop(f *firer, due ...dom.Claimed) (*schedule.Loop, *queue, *alerts) {
	q := &queue{due: due, streak: map[int64]int{}, results: map[int64][]dom.Result{}}
	a := &alerts{}
	return &schedule.Loop{Q: q, F: f, Alerts: a, Unattended: func(context.Context) (bool, error) { return true, nil }}, q, a
}

func ok(int) (chat.Result, error) {
	return chat.Result{Status: "ok", Note: strings.Repeat("The images are current. ", 40), RunID: 55}, nil
}

func TestADueScheduleFiresItsPromptInItsChatUnderTheKeyOfItsMoment(t *testing.T) {
	f := &firer{res: ok}
	l, q, a := newLoop(f, claimed(1))
	if n, err := l.Tick(context.Background()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	l.Wait()
	if len(f.keys) != 1 || f.keys[0] != "schedule:1:1800000000" || f.texts[0] != "Do the task." {
		t.Errorf("keys %v texts %v", f.keys, f.texts)
	}
	r := q.results[1]
	if len(r) != 1 || r[0].Status != dom.OK || r[0].RunID != 55 || len([]rune(r[0].Note)) > schedule.NoteLen+1 {
		t.Errorf("%+v", r)
	}
	if len(a.raised) != 0 || len(a.gone) != 1 || a.gone[0] != dom.AlertKey(1) {
		t.Errorf("alerts raised %v resolved %v", a.raised, a.gone)
	}
}

// One failure is recorded and nothing more; the second in a row raises the owner's alert; the next success clears it; an interruption is neither.
func TestTheOwnerIsAlertedOnlyWhenARunFailsTwiceInARow(t *testing.T) {
	step := 0
	outcomes := []chat.Result{{Status: "failed", Note: "The turn ended failed: no model."}, {Status: "failed", Note: "The turn ended failed: no model."}, {Status: "interrupted", Note: "the app stopped while it ran"}, {Status: "ok", Note: "fine"}}
	f := &firer{res: func(int) (chat.Result, error) { r := outcomes[step]; return r, nil }}
	l, q, a := newLoop(f)
	run := func() {
		q.due = []dom.Claimed{claimed(1)}
		l.Tick(context.Background())
		l.Wait()
		step++
	}
	run()
	if len(a.raised) != 0 {
		t.Fatalf("alert after the first failure: %v", a.raised)
	}
	run()
	if len(a.raised) != 1 || !strings.HasPrefix(a.raised[0], dom.AlertKey(1)+"|schedule_failed|") || !strings.Contains(a.raised[0], "twice") && !strings.Contains(a.raised[0], "2 times") {
		t.Fatalf("after the second failure: %v", a.raised)
	}
	run()
	if len(a.raised) != 1 || len(a.gone) != 0 {
		t.Errorf("an interruption raised or cleared an alert: %v %v", a.raised, a.gone)
	}
	run()
	if len(a.gone) != 1 {
		t.Errorf("a success did not clear the alert: %v", a.gone)
	}
}

func TestAClaimThatCannotRunIsEndedFailedWithoutFiring(t *testing.T) {
	f := &firer{res: ok}
	c := claimed(1)
	c.Cannot = "there is no deputy-owner agent to run it"
	l, q, _ := newLoop(f, c)
	l.Tick(context.Background())
	l.Wait()
	if len(f.keys) != 0 || len(q.results[1]) != 1 || q.results[1][0].Status != dom.Failed || q.results[1][0].Note != c.Cannot {
		t.Errorf("fired %v, results %+v", f.keys, q.results[1])
	}
}

func TestAFailureToStartAndAMomentFiredBeforeAreRecordedInWords(t *testing.T) {
	f := &firer{res: func(n int) (chat.Result, error) {
		if n == 1 {
			return chat.Result{}, errors.New("database is down")
		}
		return chat.Result{}, chat.ErrFired
	}}
	l, q, _ := newLoop(f, claimed(1), claimed(2))
	l.Cap = 2
	l.Tick(context.Background())
	l.Wait()
	var notes []string
	for _, id := range []int64{1, 2} {
		for _, r := range q.results[id] {
			notes = append(notes, r.Status+": "+r.Note)
		}
	}
	joined := strings.Join(notes, " / ")
	if !strings.Contains(joined, "failed: could not start: database is down") || !strings.Contains(joined, "interrupted: ") {
		t.Errorf("%s", joined)
	}
}

// At most Cap runs at once: a tick claims only the free places, so a due schedule waits (unclaimed, its next run unmoved) rather than being claimed and held.
func TestATickClaimsOnlyTheFreePlaces(t *testing.T) {
	release := make(chan struct{})
	f := &firer{res: func(int) (chat.Result, error) { <-release; return ok(0) }}
	l, q, _ := newLoop(f, claimed(1), claimed(2), claimed(3))
	l.Cap = 2
	if n, _ := l.Tick(context.Background()); n != 2 {
		t.Fatalf("first tick claimed %d, want 2", n)
	}
	if n, _ := l.Tick(context.Background()); n != 0 {
		t.Fatalf("a full loop claimed %d more", n)
	}
	for _, m := range q.limits {
		if m < 1 {
			t.Errorf("a full loop asked the store for %v", q.limits)
		}
	}
	close(release)
	l.Wait()
	if n, _ := l.Tick(context.Background()); n != 1 {
		t.Fatalf("after they ended, claimed %d, want the third", n)
	}
	l.Wait()
}

// A scheduled run is unattended: it obeys the owner's switch allow_unattended_oauth as the deputy-owner's own checks do (pkg/deputy Checks.Unattended, the one rule). Off on an OAuth
// subscription: nothing is fired, and the schedule's line says why. A rule that cannot be read, or none wired, refuses too: it fails closed.
func TestAScheduledRunObeysTheUnattendedSwitchAndFailsClosed(t *testing.T) {
	cases := []struct {
		name string
		gate func(context.Context) (bool, error)
		note string
	}{
		{"off", func(context.Context) (bool, error) { return false, nil }, "allow_unattended_oauth"},
		{"unreadable", func(context.Context) (bool, error) { return false, errors.New("the database is down") }, "the database is down"},
		{"none wired", nil, "allow_unattended_oauth"},
	}
	for _, c := range cases {
		f := &firer{res: ok}
		l, q, _ := newLoop(f, claimed(1))
		l.Unattended = c.gate
		if n, err := l.Tick(context.Background()); err != nil || n != 1 {
			t.Fatal(c.name, n, err)
		}
		l.Wait()
		r := q.results[1]
		if len(f.keys) != 0 || len(r) != 1 || r[0].Status != dom.Failed || r[0].RunID != 0 || !strings.Contains(r[0].Note, c.note) || !strings.Contains(r[0].Note, "not run") {
			t.Errorf("%s: fired %v, result %+v", c.name, f.keys, r)
		}
	}
}

// A duty is carried out by the app itself: no turn is fired with its text, and an app that does not carry it out says so.
func TestADutyRunsInPlaceOfATurn(t *testing.T) {
	c := claimed(1)
	c.Duty = dom.DutyMemory
	for want, duty := range map[string]func(context.Context, dom.Claimed) dom.Result{
		"ok: 2 verified": func(context.Context, dom.Claimed) dom.Result { return dom.Result{Status: dom.OK, Note: "2 verified"} },
		"failed: not run: this app does not carry out this task": nil,
	} {
		f := &firer{res: ok}
		l, q, _ := newLoop(f, c)
		l.Duty = duty
		l.Tick(context.Background())
		l.Wait()
		if r := q.results[1]; len(f.keys) != 0 || len(r) != 1 || r[0].Status+": "+r[0].Note != want {
			t.Errorf("fired %v, results %+v, want %q", f.keys, r, want)
		}
	}
}

// While the factory is paused no task is claimed: it stays due, nothing is recorded as failed, and it runs once the pause ends.
func TestNothingIsClaimedWhilePaused(t *testing.T) {
	f := &firer{res: ok}
	l, q, a := newLoop(f, claimed(1))
	paused := true
	l.Paused = func(context.Context) bool { return paused }
	if n, err := l.Tick(context.Background()); err != nil || n != 0 || len(q.due) != 1 || len(q.results) != 0 || len(a.raised) != 0 {
		t.Fatalf("paused: claimed %d, %v, results %v", n, err, q.results)
	}
	paused = false
	if n, err := l.Tick(context.Background()); err != nil || n != 1 {
		t.Fatalf("after the pause: %d, %v", n, err)
	}
	l.Wait()
	if len(f.keys) != 1 {
		t.Errorf("fired %v", f.keys)
	}
}
