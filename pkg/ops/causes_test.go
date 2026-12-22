package ops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/contract"
)

func sig(t *testing.T, c Cause) map[string]Signal {
	t.Helper()
	l, err := c.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]Signal{}
	for _, s := range l {
		m[s.Key] = s
	}
	return m
}

func TestEngineCause(t *testing.T) {
	h := contract.Health{LoopAgeSeconds: 0.4, MaxOverdueSecs: 10}
	c := EngineCause(func(context.Context) contract.Health { return h })
	if m := sig(t, c); m["engine.loop"].Firing || m["engine.overdue"].Firing || len(m) != 2 {
		t.Fatalf("a healthy engine fires: %+v", m)
	}
	h = contract.Health{LoopAgeSeconds: 75, MaxOverdueSecs: 900, Active: 2, LastError: "tick: deadlock"}
	m := sig(t, c)
	if !m["engine.loop"].Firing || !strings.HasPrefix(m["engine.loop"].Text, StallText(75)) || !strings.Contains(m["engine.loop"].Text, "deadlock") {
		t.Errorf("stalled loop: %+v", m["engine.loop"])
	}
	if !m["engine.overdue"].Firing || !strings.Contains(m["engine.overdue"].Text, "15 min") {
		t.Errorf("overdue: %+v", m["engine.overdue"])
	}
	h = contract.Health{LoopAgeSeconds: 1, LastError: "health: database down"}
	if m := sig(t, c); len(m) != 1 { // the overdue figure was not read: no verdict on it
		t.Errorf("an unread overdue figure was judged: %+v", m)
	}
}

func TestReadinessCause(t *testing.T) {
	used := 70
	var vault error
	c := ReadinessCause(Probes{
		Disk:  func(context.Context) (int, int, error) { return used, 90, nil },
		Vault: func(context.Context) error { return vault },
	})
	if m := sig(t, c); m["ready.disk"].Firing || m["ready.vault"].Firing || len(m) != 2 {
		t.Fatalf("healthy host fires: %+v", m)
	}
	used, vault = 81, errors.New("answered HTTP 503")
	m := sig(t, c)
	if !m["ready.disk"].Firing || m["ready.disk"].Text != "The disk is 81% full. New runs are refused at 90%." {
		t.Errorf("disk: %+v", m["ready.disk"])
	}
	if !m["ready.vault"].Firing || !strings.Contains(m["ready.vault"].Text, "HTTP 503") {
		t.Errorf("vault: %+v", m["ready.vault"])
	}
	// hysteresis: raised at stop-10, cleared only at stop-15; between the two, no verdict
	used = 77
	if s, ok := sig(t, c)["ready.disk"]; ok {
		t.Errorf("inside the band (77%%, stop 90) the disk was judged: %+v", s)
	}
	used = 75
	if s, ok := sig(t, c)["ready.disk"]; !ok || s.Firing {
		t.Errorf("at stop-15 the disk did not clear: %+v %v", s, ok)
	}
}

func TestCICause(t *testing.T) {
	runs := map[string]*connector.CIRuns{}
	read := func(_ context.Context, slug string) (*connector.CIRuns, error) { return runs[slug], nil }
	lim := time.Hour
	c := CICause(func(context.Context) ([]string, error) { return []string{"paranoia"}, nil }, read, func(context.Context) time.Duration { return lim })
	runs["paranoia"] = &connector.CIRuns{Base: connector.CIBase{Branch: "main", CI: connector.CI{State: connector.CINone}}}
	head := func(state string, rs ...connector.CIRun) *connector.CIRuns {
		return &connector.CIRuns{Base: connector.CIBase{Branch: "main", CI: connector.CI{State: state, SHA: "fa70cc1b90cd", Runs: rs}}}
	}
	runs["paranoia"] = head(connector.CIRed, connector.CIRun{Workflow: "smoke.yml", State: connector.CIRed, URL: "https://f/runs/9"})
	if s := sig(t, c)["ci.red"]; !s.Firing || !strings.Contains(s.Text, "paranoia on main (fa70cc1)") || !strings.Contains(s.Text, "smoke.yml https://f/runs/9") {
		t.Errorf("red: %+v", s)
	}
	runs["paranoia"] = head(connector.CIGreen, connector.CIRun{Workflow: "smoke.yml", State: connector.CIGreen, Created: time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)})
	if m := sig(t, c); m["ci.red"].Firing || m["ci.stale"].Firing {
		t.Errorf("a green head from two days ago (a quiet repository) fires: %+v", m)
	}
	runs["paranoia"] = head(connector.CIPending, connector.CIRun{Workflow: "smoke.yml", State: connector.CIPending, URL: "https://f/runs/10", Created: time.Now().Add(-90 * time.Minute).UTC().Format(time.RFC3339)})
	if s := sig(t, c)["ci.stale"]; !s.Firing || !strings.Contains(s.Text, "smoke.yml pending for 1 h 30 min") || !strings.Contains(s.Text, "the limit") {
		t.Errorf("a run unfinished past the limit: %+v", s)
	}
	lim = 3 * time.Hour
	if s := sig(t, c)["ci.stale"]; s.Firing {
		t.Errorf("a run inside the limit fires: %+v", s)
	}
}

// The watchdog's heartbeat ("<unix seconds> <result>", written by ops/watchdog/ao-watchdog at the end of each run): its time and its last result, in words, and watchdog.stale
// from it. Not configured, never run, old, unreadable and "could not send" fire; a heartbeat older than the app's own start is waited for (a reboot does not trip it).
func TestWatchdogCause(t *testing.T) {
	p := filepath.Join(t.TempDir(), "heartbeat")
	long := time.Now().Add(-time.Hour) // the app has run for an hour
	beat := func(at time.Time, result string) {
		os.WriteFile(p, []byte(fmt.Sprintf("%d %s\n", at.Unix(), result)), 0o644)
	}
	c := Watchdog{Heartbeat: p, Started: long}.Cause()
	if s := sig(t, c)["watchdog.stale"]; !s.Firing || !strings.Contains(s.Text, "never run") {
		t.Errorf("missing: %+v", s)
	}
	beat(time.Now().Add(-5*time.Minute), "ok")
	if s := sig(t, c)["watchdog.stale"]; !s.Firing || !strings.Contains(s.Text, "last ran 5 min ago") {
		t.Errorf("old: %+v", s)
	}
	beat(time.Now().Add(-20*time.Second), "ok")
	if s := sig(t, c)["watchdog.stale"]; s.Firing {
		t.Errorf("fresh: %+v", s)
	}
	if r := (Watchdog{Heartbeat: p, Started: long}).Read(); !r.OK || !strings.Contains(r.Words, "last ran 20 s ago: ok") {
		t.Errorf("fresh words: %+v", r)
	}
	beat(time.Now().Add(-20*time.Second), "sent: Factory down")
	if r := (Watchdog{Heartbeat: p, Started: long}).Read(); !r.OK || !strings.Contains(r.Words, "sent: Factory down") {
		t.Errorf("sent words: %+v", r)
	}
	beat(time.Now().Add(-20*time.Second), "NOT SENT: the broker did not take it (HTTP 000)")
	if s := sig(t, c)["watchdog.stale"]; !s.Firing || !strings.Contains(s.Text, "could not send") || !strings.Contains(s.Text, "HTTP 000") {
		t.Errorf("not sent: %+v", s)
	}
	os.WriteFile(p, []byte("garbage"), 0o644)
	if s := sig(t, c)["watchdog.stale"]; !s.Firing || !strings.Contains(s.Text, "cannot be read") {
		t.Errorf("unreadable: %+v", s)
	}
	// after a reboot: the heartbeat is from before the app started; within the stale limit of the start it is waited for, not raised
	beat(time.Now().Add(-2*time.Hour), "ok")
	fresh := Watchdog{Heartbeat: p, Started: time.Now().Add(-30 * time.Second)}
	if r := fresh.Read(); r.OK || r.Firing || !r.Waiting {
		t.Errorf("after a reboot: %+v", r)
	}
	if _, ok := sig(t, fresh.Cause())["watchdog.stale"]; ok {
		t.Errorf("after a reboot the cause judged the old heartbeat")
	}
	// not configured: raised, in words
	if s := sig(t, (Watchdog{Started: long}).Cause())["watchdog.stale"]; !s.Firing || !strings.Contains(s.Text, "watchdog is not configured") {
		t.Errorf("no path: %+v", s)
	}
}

// The watchdog's timer cannot trip watchdog.stale on its own: its first run after boot and two more intervals fit inside the stale limit.
func TestWatchdogTimerFitsTheStaleLimit(t *testing.T) {
	b, err := os.ReadFile("../../ops/units/ao-watchdog.timer")
	if err != nil {
		t.Fatal(err)
	}
	val := func(k string) time.Duration {
		for _, l := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(l, k+"="); ok {
				d, err := time.ParseDuration(strings.ReplaceAll(v, "min", "m"))
				if err != nil {
					t.Fatalf("%s=%s: %v", k, v, err)
				}
				return d
			}
		}
		t.Fatalf("no %s in the timer", k)
		return 0
	}
	boot, every := val("OnBootSec"), val("OnUnitActiveSec")
	if boot+2*every >= WatchdogStale {
		t.Fatalf("OnBootSec %s + 2 x %s is not inside the stale limit %s", boot, every, WatchdogStale)
	}
}

// card_slow (R46 item 3): a card being worked is slow when its open stay is more than the factor times the median of its stage's finished stays in its project, judged from
// CardSlowSamples finished stays on. Another project's stays and a stage with too few finished stays judge nothing.
func TestACardIsSlowAgainstItsStagesMedian(t *testing.T) {
	var stays []Stay
	for _, s := range []float64{60, 100, 120, 140, 600} { // median 120
		stays = append(stays, Stay{Card: "P-1", Project: "p", Stage: "Build", Seconds: s})
	}
	stays = append(stays,
		Stay{Card: "P-2", Project: "p", Stage: "Build", Seconds: 361, Open: true},  // > 3 x 120
		Stay{Card: "P-3", Project: "p", Stage: "Build", Seconds: 359, Open: true},  // within
		Stay{Card: "Q-1", Project: "q", Stage: "Build", Seconds: 9999, Open: true}, // q has no finished Build stays
		Stay{Card: "P-4", Project: "p", Stage: "QA", Seconds: 9999, Open: true},    // p's QA has none either
		Stay{Card: "P-5", Project: "p", Stage: "QA", Seconds: 10},
	)
	slow, med := SlowCards(stays, 3)
	if len(slow) != 1 || slow[0].Card != "P-2" || med["p\x00Build"] != 120 {
		t.Fatalf("slow %+v, medians %v", slow, med)
	}
	c := CardSlowCause(func(context.Context) ([]Stay, error) { return stays, nil }, func(context.Context) float64 { return 3 })
	sigs, err := c.Check(context.Background())
	if err != nil || len(sigs) != 1 || sigs[0].Key != "card_slow" || !sigs[0].Firing || !strings.Contains(sigs[0].Text, "P-2 in Build for 6 min (median 2 min)") {
		t.Fatalf("one card_slow signal naming P-2: %+v %v", sigs, err)
	}
	c = CardSlowCause(func(context.Context) ([]Stay, error) { return stays, nil }, func(context.Context) float64 { return 4 })
	if sigs, _ := c.Check(context.Background()); len(sigs) != 1 || sigs[0].Firing {
		t.Fatalf("with factor 4 nothing is slow, and the key is judged clear: %+v", sigs)
	}
}

// The alert judges the base branch's head only: a green base with a red open request fires nothing (a red request is its author's to fix, not an alert).
func TestACiRedRequestOnAGreenBaseFiresNothing(t *testing.T) {
	read := func(context.Context, string) (*connector.CIRuns, error) {
		return &connector.CIRuns{
			Base: connector.CIBase{Branch: "main", CI: connector.CI{State: connector.CIGreen, SHA: "aaaaaaaa", Runs: []connector.CIRun{{Workflow: "smoke.yml", State: connector.CIGreen}}}},
			PRs:  []connector.CIPull{{Number: 4, URL: "p", CI: connector.CI{State: connector.CIRed, Runs: []connector.CIRun{{Workflow: "smoke.yml", State: connector.CIRed}}}}},
		}, nil
	}
	c := CICause(func(context.Context) ([]string, error) { return []string{"paranoia"}, nil }, read, nil)
	if m := sig(t, c); m["ci.red"].Firing || m["ci.stale"].Firing {
		t.Errorf("a red request on a green base fires: %+v", m)
	}
}

// One host that cannot be asked does not hide another that is red, and is said in words as an error of the check, never as a red build. And a round that could not read every project
// judges nothing as clear: a project not read keeps whatever alert it had.
func TestAHostThatErrorsDoesNotHideARedOneNorClearAnAlert(t *testing.T) {
	read := func(_ context.Context, slug string) (*connector.CIRuns, error) {
		if slug == "down" {
			return nil, errors.New("the code host does not answer")
		}
		return &connector.CIRuns{Base: connector.CIBase{Branch: "main", CI: connector.CI{State: connector.CIRed, SHA: "bbbbbbbb", Runs: []connector.CIRun{{Workflow: "smoke.yml", State: connector.CIRed, URL: "https://f/runs/3"}}}}}, nil
	}
	c := CICause(func(context.Context) ([]string, error) { return []string{"down", "up"}, nil }, read, nil)
	sigs, err := c.Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "down") || !strings.Contains(err.Error(), "the code host does not answer") {
		t.Errorf("the failing host is not said in words: %v", err)
	}
	if len(sigs) != 1 || sigs[0].Key != "ci.red" || !sigs[0].Firing || !strings.Contains(sigs[0].Text, "up on main") || strings.Contains(sigs[0].Text, "down") {
		t.Errorf("the red host must fire alone, without naming the failing one: %+v", sigs)
	}
	green := func(_ context.Context, slug string) (*connector.CIRuns, error) {
		if slug == "down" {
			return nil, errors.New("the code host does not answer")
		}
		return &connector.CIRuns{Base: connector.CIBase{Branch: "main", CI: connector.CI{State: connector.CIGreen, SHA: "cccccccc", Runs: []connector.CIRun{{Workflow: "smoke.yml", State: connector.CIGreen}}}}}, nil
	}
	c = CICause(func(context.Context) ([]string, error) { return []string{"down", "up"}, nil }, green, nil)
	if sigs, _ := c.Check(context.Background()); len(sigs) != 0 {
		t.Errorf("a green read of one host while the other is unread clears nothing, but it said %+v", sigs)
	}
}

// The hosts are asked once per interval, not once per 30 s round: the rounds between repeat the answer, so the CI check costs the history and the hosts nothing.
func TestTheCiCheckAsksTheHostsOncePerInterval(t *testing.T) {
	asked := 0
	read := func(context.Context, string) (*connector.CIRuns, error) {
		asked++
		return &connector.CIRuns{Base: connector.CIBase{Branch: "main", CI: connector.CI{State: connector.CIRed, SHA: "dddddddd", Runs: []connector.CIRun{{Workflow: "w", State: connector.CIRed}}}}}, nil
	}
	c := CICause(func(context.Context) ([]string, error) { return []string{"paranoia"}, nil }, read, nil, time.Hour)
	for i := 0; i < 5; i++ {
		if m := sig(t, c); !m["ci.red"].Firing {
			t.Fatalf("round %d: the red answer was not kept: %+v", i, m)
		}
	}
	if asked != 1 {
		t.Errorf("five rounds asked the host %d times, want 1", asked)
	}
	c = CICause(func(context.Context) ([]string, error) { return []string{"paranoia"}, nil }, read, nil, time.Nanosecond)
	asked = 0
	for i := 0; i < 3; i++ {
		time.Sleep(time.Millisecond)
		sig(t, c)
	}
	if asked != 3 {
		t.Errorf("with the interval over, %d asks of 3 rounds", asked)
	}
}

type fakeHosts struct {
	verbs map[string][]string // project -> the verbs its manifest offers
	calls []string
	prs   []any
}

func (f *fakeHosts) Call(_ context.Context, project, verb string, in any) ([]byte, error) {
	f.calls = append(f.calls, project+"/"+verb)
	if verb == "manifest" {
		return []byte(`{"profile":"code","verbs":["` + strings.Join(f.verbs[project], `","`) + `"]}`), nil
	}
	f.prs = append(f.prs, in.(map[string]any)["prs"])
	return []byte(`{"base":{"branch":"main","state":"none","sha":"a1","runs":[]},"prs":[],"more":0}`), nil
}

// The projects that are read are those whose connector offers ci_runs, asked once (the capability is kept), and the alert asks for the base branch alone.
func TestTheCiCodeListsOnlyProjectsThatOfferCIRunsAndAsksTheManifestOnce(t *testing.T) {
	h := &fakeHosts{verbs: map[string][]string{"a": {"manifest", "ci_runs"}, "b": {"manifest"}}}
	c := &CICode{List: func(context.Context) ([]string, error) { return []string{"a", "b"}, nil }, Call: h}
	for i := 0; i < 3; i++ {
		got, err := c.Projects(context.Background())
		if err != nil || len(got) != 1 || got[0] != "a" {
			t.Fatalf("projects: %v %v", got, err)
		}
	}
	if _, err := c.Read(context.Background(), "a", false); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(context.Background(), "b", true); !errors.Is(err, connector.ErrNoCIRuns) {
		t.Errorf("a connector without ci_runs: %v", err)
	}
	if got := strings.Join(h.calls, " "); got != "a/manifest b/manifest a/ci_runs" || len(h.prs) != 1 || h.prs[0] != false {
		t.Errorf("calls %q, prs flag %v: want one manifest per project, and the base branch alone", got, h.prs)
	}
}

// A failed read is not kept for the interval: the next round asks again, so one hiccup of a host is one failed round, and only a failure that lasts FailRounds rounds is an alert.
func TestAFailedCiReadIsAskedAgainNextRound(t *testing.T) {
	asked, down := 0, true
	read := func(context.Context, string) (*connector.CIRuns, error) {
		asked++
		if down {
			return nil, errors.New("the code host does not answer")
		}
		return &connector.CIRuns{Base: connector.CIBase{Branch: "main", CI: connector.CI{State: connector.CINone}}}, nil
	}
	c := CICause(func(context.Context) ([]string, error) { return []string{"paranoia"}, nil }, read, nil, time.Hour)
	if _, err := c.Check(context.Background()); err == nil {
		t.Fatal("the failing read was not an error")
	}
	down = false
	if _, err := c.Check(context.Background()); err != nil || asked != 2 {
		t.Errorf("the round after a failure: err %v, %d asks, want it asked again and answered", err, asked)
	}
}
