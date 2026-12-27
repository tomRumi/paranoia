package deputy_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
)

// limitSite is a check whose runs end as the fixture's agent says, on a clock the test sets.
type limitSite struct {
	*fixture
	now    time.Time
	starts int
}

func newLimitSite(t *testing.T) *limitSite {
	f := &limitSite{fixture: newFixture(t), now: time.Now()}
	f.checks.Now = func() time.Time { return f.now }
	f.agent.onStart = func(contract.WakeSpec) { f.starts++ }
	return f
}

// restart is the app starting again on the same database.
func (f *limitSite) restart(t *testing.T) {
	old := f.checks
	f.checks = &deputy.Checks{DB: old.DB, R: old.R, Alerts: old.Alerts, Observer: old.Observer, Now: old.Now}
	if _, err := f.checks.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (f *limitSite) tick(t *testing.T) int {
	t.Helper()
	n, err := f.checks.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f.checks.Wait()
	return n
}

// limited makes the next runs end on the model's limit; reset 0: a plain overload, no hold.
func (f *limitSite) limited(reset time.Time) {
	f.agent.exit, f.agent.report = 12, nil
	if !reset.IsZero() {
		f.agent.report = []byte(fmt.Sprintf(`{"limit":{"kind":"session limit","resets_at":%d}}`, reset.Unix()))
	}
}

func (f *limitSite) passes(t *testing.T) {
	f.agent.exit, f.agent.report = 0, nil
	f.agent.onStart = func(sp contract.WakeSpec) {
		f.starts++
		f.read(t, sp, f.key())
		f.submit(sp, "pass")
	}
}

func (f *limitSite) wait(t *testing.T) string {
	t.Helper()
	w, err := f.checks.LimitWait(context.Background(), f.key())
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (f *limitSite) alertList(t *testing.T) []string {
	t.Helper()
	l, err := f.alerts.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range l {
		out = append(out, fmt.Sprint(a))
	}
	return out
}

func TestACheckCutByTheLimitRunsAgainOnceItEnds(t *testing.T) {
	f := newLimitSite(t)
	f.limited(f.now.Add(time.Hour))
	if n := f.tick(t); n != 1 {
		t.Fatal(n)
	}
	var run, linked int64
	f.pool.QueryRow(context.Background(), `SELECT max(id) FROM ao.runs WHERE kind='check'`).Scan(&run)
	var summary string
	f.pool.QueryRow(context.Background(), `SELECT run_id, summary FROM ao.history WHERE action='deputy.wait'`).Scan(&linked, &summary)
	if linked != run || !strings.Contains(summary, fmt.Sprintf("R-%d", run)) {
		t.Errorf("history links run %d (%q), the ended run is %d", linked, summary, run)
	}
	if v, _, a := f.latest(f.key()); v != "" || a != 2 || len(f.alertList(t)) != 0 {
		t.Fatalf("after the limit: verdict %q attempt %d alerts %v", v, a, f.alertList(t))
	}
	if w := f.wait(t); !strings.HasPrefix(w, "Waits for the model's limit. ") || !strings.Contains(w, "goes on at") {
		t.Errorf("the page says %q", w)
	}
	f.restart(t)
	f.exec(t, `UPDATE ao.providers SET hold_seen='epoch'`)
	f.now = f.now.Add(59 * time.Minute)
	if n := f.tick(t); n != 0 || f.starts != 1 {
		t.Fatalf("a run before the limit ended: %d, %d in all", n, f.starts)
	}
	var seen bool
	f.pool.QueryRow(context.Background(), `SELECT bool_or(hold_seen>'epoch') FROM ao.providers`).Scan(&seen)
	if !seen {
		t.Error("the held check was not marked on the hold")
	}
	f.passes(t)
	f.now = f.now.Add(2 * time.Minute)
	if w := f.wait(t); w != "" {
		t.Errorf("after the limit the page says %q", w)
	}
	if n, m := f.tick(t), f.tick(t); n != 1 || m != 0 {
		t.Fatalf("after the limit: %d then %d runs", n, m)
	}
	if v, s, a := f.latest(f.key()); v != "pass" || a != 2 || len(f.alertList(t)) != 0 {
		t.Fatalf("%q %q attempt %d alerts %v", v, s, a, f.alertList(t))
	}
}

func TestACheckCutByAnOverloadWaitsTheBackOff(t *testing.T) {
	f := newLimitSite(t)
	f.limited(time.Time{})
	f.tick(t)
	if w := f.wait(t); !strings.Contains(w, "overloaded, tried again at") {
		t.Errorf("the page says %q", w)
	}
	f.restart(t)
	f.passes(t)
	// a newer check takes the place the waiting one does not
	f.checks.Cap = 1
	f.doneCard(t, 42, "now()")
	f.agent.onStart = func(sp contract.WakeSpec) { f.starts++; f.submit(sp, "fail") }
	f.now = f.now.Add(4 * time.Minute)
	if n := f.tick(t); n != 1 {
		t.Fatalf("the newer check: %d runs", n)
	}
	if v, _, _ := f.latest(f.keyOf(42)); v != "fail" {
		t.Fatalf("the newer check: %q", v)
	}
	if v, _, _ := f.latest(f.key()); v != "" || f.starts != 2 {
		t.Fatalf("the overloaded check ran before the back-off: %q, %d runs", v, f.starts)
	}
	f.passes(t)
	f.now = f.now.Add(2 * time.Minute)
	if n := f.tick(t); n != 1 {
		t.Fatalf("after the back-off: %d runs", n)
	}
	if v, _, _ := f.latest(f.key()); v != "pass" {
		t.Fatal(v)
	}
}

func TestAVerdictHandedInBeforeTheLimitIsKept(t *testing.T) {
	f := newLimitSite(t)
	f.limited(f.now.Add(time.Hour))
	f.agent.onStart = func(sp contract.WakeSpec) { f.starts++; f.submit(sp, "fail") }
	f.tick(t)
	f.now = f.now.Add(2 * time.Hour)
	f.tick(t)
	if v, _, a := f.latest(f.key()); v != "fail" || a != 1 || f.starts != 1 {
		t.Fatalf("%q attempt %d, %d runs", v, a, f.starts)
	}
}

func TestAnyOtherEndWithoutAVerdictIsNotRepeated(t *testing.T) {
	for name, end := range map[string]func(f *limitSite, sp contract.WakeSpec){
		"crash":      func(f *limitSite, _ contract.WakeSpec) { f.agent.exit = 1 },
		"time limit": func(f *limitSite, _ contract.WakeSpec) { f.agent.exit = 137 },
		"lost run":   func(f *limitSite, _ contract.WakeSpec) { f.agent.lost = true },
		// a run a person stopped can carry the limit's exit code too
		"stopped": func(f *limitSite, sp contract.WakeSpec) {
			f.agent.exit = 12
			if _, err := f.pool.Exec(context.Background(), `UPDATE ao.runs SET status='cancelled', reason='stopped', cancel_requested_at=now() WHERE run_key=$1`, sp.RunKey); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLimitSite(t)
			f.agent.onStart = func(sp contract.WakeSpec) {
				f.starts++
				f.agent.mu.Lock()
				defer f.agent.mu.Unlock()
				end(f, sp)
			}
			f.tick(t)
			f.now = f.now.Add(24 * time.Hour)
			f.tick(t)
			if v, s, _ := f.latest(f.key()); v != "cannot_check" || f.starts != 1 || len(f.alertList(t)) != 1 {
				t.Fatalf("%q %q, %d runs, alerts %v", v, s, f.starts, f.alertList(t))
			}
		})
	}
}

func TestTheThirdLimitRunInARowEndsTheCheck(t *testing.T) {
	f := newLimitSite(t)
	f.limited(time.Time{})
	for range 5 {
		f.tick(t)
		f.restart(t) // the count is kept
		f.now = f.now.Add(time.Hour)
	}
	v, s, a := f.latest(f.key())
	al := f.alertList(t)
	if f.starts != 3 || v != "cannot_check" || a != 3 || !strings.Contains(s, "model's limit") || len(al) != 1 || !strings.Contains(al[0], "model's limit") {
		t.Fatalf("%d runs, %q %q attempt %d, alerts %v", f.starts, v, s, a, al)
	}
	if ok, err := f.checks.Queue(context.Background(), f.key(), f.owner()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	for range 5 {
		f.tick(t)
		f.now = f.now.Add(time.Hour)
	}
	if v, _, a := f.latest(f.key()); f.starts != 6 || v != "cannot_check" || a != 6 {
		t.Fatalf("after Check now: %d runs, %q attempt %d", f.starts, v, a)
	}
}

// A card that left Done and came back has a new placement: the check that still waits for the old one must not run under the new one's run key.
func TestAWaitingCheckOfAnOldPlacementNeverStarts(t *testing.T) {
	f := newLimitSite(t)
	f.limited(f.now.Add(time.Hour))
	f.tick(t)
	f.exec(t, `UPDATE ao.cards SET placement_seq=placement_seq+1 WHERE no=41`)
	f.passes(t)
	var keys []string
	passed := f.agent.onStart
	f.agent.onStart = func(sp contract.WakeSpec) { keys = append(keys, sp.RunKey); passed(sp) }
	f.now = f.now.Add(2 * time.Hour)
	f.tick(t)
	if len(keys) != 1 || !strings.HasSuffix(keys[0], ":p3:a1") {
		t.Fatalf("started %v, want only the new placement's first attempt", keys)
	}
}
