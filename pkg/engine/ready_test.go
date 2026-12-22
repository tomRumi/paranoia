package engine_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/ready"
)

// scriptedReadiness answers the readiness question as the test says, and counts the questions.
type scriptedReadiness struct {
	mu    sync.Mutex
	rep   ready.Report
	err   error
	asked int
}

func (s *scriptedReadiness) Ready(context.Context, contract.WakeSpec) (ready.Report, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked++
	return s.rep, s.err
}

func (s *scriptedReadiness) set(rep ready.Report, err error) {
	s.mu.Lock()
	s.rep, s.err = rep, err
	s.mu.Unlock()
}

func (s *scriptedReadiness) questions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked
}

func okReport() ready.Report {
	return ready.Report{Ready: true, Problems: []ready.Problem{}, Checked: []string{"everything"}}
}

func problem(c ready.Class, code, text, provider string, retry time.Duration) ready.Report {
	r := ready.Report{}
	r.Add(ready.Problem{Code: code, Class: c, Text: text, Provider: provider, RetryIn: retry})
	return r
}

func readyRig(t *testing.T, sr *scriptedReadiness) *rig {
	t.Helper()
	r := newRig(t, engine.Config{ReadyRetry: 400 * time.Millisecond}, func(d *engine.Deps) { d.Ready = sr })
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	return r
}

// slotsHeld counts the slots held by runs of a card that WAITS or is Blocked. In one statement: the card that waits for the environment is looked at again every ReadyRetry and
// begins a new attempt in between (a run, a slot, a card that is `starting`), so a slot counted in one query and a state read in another could be two moments (the first version
// counted slots alone and failed about one run in ten: the test was racing the retry).
func (r *rig) slotsHeld(card int64) int {
	return r.count(`SELECT count(*) FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id WHERE r.card_id=$1 AND r.slot_pool IS NOT NULL
		AND c.state IN ('waiting_infra','waiting_provider','waiting_slot','waiting_wip','waiting_gate','waiting_owner','blocked')`, card)
}

// An environment problem (design 10.1): no container is made, the run ends and its slot is free, the card waits in words, no attempt is spent, and when the environment is back the
// card goes on by itself.
func TestAnEnvironmentProblemMakesTheCardWaitAndItResumesByItself(t *testing.T) {
	sr := &scriptedReadiness{rep: problem(ready.Environment, "squid_down", "The egress proxy is down (no route). The run is asked again by itself.", "", 0)}
	r := readyRig(t, sr)
	id := r.card("demo", "env")
	r.move(id, "build")
	v := r.waitState(id, "waiting_infra", 10*time.Second)
	if !strings.Contains(v.Detail, "egress proxy is down") {
		t.Fatalf("the card does not say why it waits: %+v", v)
	}
	if n := len(r.fl.Names()); n != 0 {
		t.Fatalf("a work container was made for a run that is not ready: %v", r.fl.Names())
	}
	for end := time.Now().Add(15 * time.Second); sr.questions() < 2 && time.Now().Before(end); { // asked again, still not ready: waited for, not a fixed pause a busy box overruns
		time.Sleep(50 * time.Millisecond)
	}
	if sr.questions() < 2 {
		t.Fatalf("the card was not looked at again by itself: %d questions", sr.questions())
	}
	if h := r.slotsHeld(id); h != 0 {
		t.Fatalf("a slot is held while the card waits: %d", h)
	}
	// the attempts of the card read at a moment it waits (in one statement with its state): between two looks it begins a new attempt, and a read in that moment sees the one in flight
	a := -1
	for end := time.Now().Add(10 * time.Second); a < 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		a = r.count(`SELECT coalesce(max(attempts),-1) FROM ao.cards WHERE id=$1 AND state='waiting_infra'`, id)
	}
	if a != 0 {
		t.Fatalf("waiting spent %d attempts of the card (-1: it never waited)", a)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='failed' AND fail_tag='INFRA' AND reason LIKE '%egress proxy%'`, id); n < 1 {
		t.Fatalf("the run that was not ready does not say so")
	}
	sr.set(okReport(), nil)
	r.waitState(id, "waiting_gate", 15*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='ok'`, id); n != 1 {
		t.Fatalf("finished runs: %d", n)
	}
}

// A configuration problem Blocks the card INFRA in words; nothing is started; Re-run after the fix goes through.
func TestAConfigurationProblemBlocksTheCardAndReRunFollowsTheFix(t *testing.T) {
	sr := &scriptedReadiness{rep: problem(ready.Configuration, "provider_auth", "Provider fakeprov refused its key (HTTP 401). Replace the secret prov-key, then Re-run.", "fakeprov", 0)}
	r := readyRig(t, sr)
	id := r.card("demo", "cfg")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 10*time.Second)
	if v.Tag != "INFRA" || !strings.Contains(v.Detail, "refused its key") {
		t.Fatalf("%+v", v)
	}
	if len(r.fl.Names()) != 0 {
		t.Fatal("a container was made for a run that is not ready")
	}
	if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND summary LIKE '%refused its key%'`, id); n != 1 { // fn-tile D7: one row per failure, not run.not_ready and card.blocked with the same words
		t.Fatalf("the failure is written to the card's history %d times, want 1", n)
	}
	sr.set(okReport(), nil)
	if _, err := r.cmd(contract.Command{Kind: "rerun", Card: id}); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 15*time.Second)
}

// An image reference that names one digest while the environment records another is not one image: the run is not started from either; the card is Blocked INFRA in words, with no
// container and no run left live (never the reference's digest over the column's: the old join let it win and the run started).
func TestAnImageThatIsNotOneImageBlocksTheCardAndStartsNothing(t *testing.T) {
	r := readyRig(t, &scriptedReadiness{rep: okReport()})
	if _, err := r.pool.Exec(r.ctx, `UPDATE ao.env_versions SET image_digest='sha256:'||repeat('a',64), image_ref=split_part(image_ref,'@',1)||'@sha256:'||repeat('b',64)`); err != nil {
		t.Fatal(err)
	}
	id := r.card("demo", "twoimages")
	r.move(id, "build")
	v := r.waitState(id, "blocked", 10*time.Second)
	if v.Tag != "INFRA" || !strings.Contains(v.Detail, "must be the same image") {
		t.Fatalf("%+v", v)
	}
	if len(r.fl.Names()) != 0 {
		t.Fatal("a container was made for an image that is not one image")
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status IN ('starting','running')`, id); n != 0 {
		t.Fatalf("live runs: %d", n)
	}
}

// When the provider is the cause (429, 529, 5xx) the card waits as waiting_provider and its chip names the provider and the retry time (design 4.5, exit 12).
func TestAProviderProblemShowsTheProviderAndTheRetryTimeOnTheChip(t *testing.T) {
	sr := &scriptedReadiness{rep: problem(ready.Environment, "provider_busy", "Provider fakeprov is busy or down (HTTP 529). It is asked again by itself.", "fakeprov", 2*time.Second)}
	r := readyRig(t, sr)
	id := r.card("demo", "prov")
	r.move(id, "build")
	v := r.waitState(id, "waiting_provider", 10*time.Second)
	if !regexp.MustCompile(`^Provider waiting: fakeprov, retry at [0-9]{2}:[0-9]{2}$`).MatchString(v.Detail) {
		t.Fatalf("chip: %q", v.Detail)
	}
	if r.slotsHeld(id) != 0 || len(r.fl.Names()) != 0 {
		t.Fatal("a slot or a container is held for a provider that is down")
	}
	sr.set(okReport(), nil)
	r.waitState(id, "waiting_gate", 20*time.Second)
}

// The launcher says that a thing it needs to prepare the run is down (the broker did not open the socket): that is an environment problem too, and it does not burn the card's attempts
// (it used to: three tries and "gave up").
func TestAPrepareThatNamesAProblemWaitsAndSpendsNoAttempt(t *testing.T) {
	sr := &scriptedReadiness{rep: okReport()}
	r := readyRig(t, sr)
	var mu sync.Mutex
	down := true
	r.fl.PrepareHook = func(context.Context, contract.WakeSpec) error {
		mu.Lock()
		defer mu.Unlock()
		if down {
			return &ready.ProblemError{Problem: ready.Problem{Code: "broker_down", Class: ready.Environment, Text: "The broker did not open the socket of this run. It is asked again by itself."}}
		}
		return nil
	}
	id := r.card("demo", "brokerdown")
	r.move(id, "build")
	v := r.waitState(id, "waiting_infra", 10*time.Second)
	if !strings.Contains(v.Detail, "broker did not open") {
		t.Fatalf("%+v", v)
	}
	r.staysWaiting(id, 2*time.Second) // more than three tries' worth
	mu.Lock()
	down = false
	mu.Unlock()
	r.waitState(id, "waiting_gate", 15*time.Second)
}

// A check that could not be run at all is the environment's problem too, never the card's.
func TestACheckThatCouldNotBeRunWaitsInsteadOfBurningAttempts(t *testing.T) {
	sr := &scriptedReadiness{err: errors.New("podman: cannot connect")}
	r := readyRig(t, sr)
	id := r.card("demo", "checkfails")
	r.move(id, "build")
	v := r.waitState(id, "waiting_infra", 10*time.Second)
	if !strings.Contains(v.Detail, "could not be run") {
		t.Fatalf("%+v", v)
	}
	r.staysWaiting(id, 2*time.Second)
}

// A ready run starts its container once, after being proven once.
func TestAReadyRunIsProvenOnceAndStartedOnce(t *testing.T) {
	sr := &scriptedReadiness{rep: okReport()}
	r := readyRig(t, sr)
	id := r.card("demo", "fine")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 15*time.Second)
	if sr.questions() != 1 {
		t.Fatalf("readiness was asked %d times for one run", sr.questions())
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND phase='work'`, id); n != 1 {
		t.Fatalf("runs in phase work: %d", n)
	}
	if got := r.fl.TotalStarts(); got != 1 {
		t.Fatalf("starts: %d", got)
	}
}

// The broker can go down between the readiness check and the start (the work launch prepares again): that is the same environment problem, handled the same way.
func TestAPrepareProblemAtTheWorkLaunchWaitsToo(t *testing.T) {
	sr := &scriptedReadiness{rep: okReport()}
	r := readyRig(t, sr)
	var mu sync.Mutex
	calls, down := 0, true
	r.fl.PrepareHook = func(context.Context, contract.WakeSpec) error {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 2 && down { // the first call is the readiness launch, the second is the work launch
			return &ready.ProblemError{Problem: ready.Problem{Code: "broker_down", Class: ready.Environment, Text: "The broker went away. It is asked again by itself."}}
		}
		return nil
	}
	id := r.card("demo", "between")
	r.move(id, "build")
	v := r.waitState(id, "waiting_infra", 10*time.Second)
	if !strings.Contains(v.Detail, "broker went away") {
		t.Fatalf("%+v", v)
	}
	if n := len(r.fl.Names()); n != 0 || r.fl.TotalStarts() != 0 {
		t.Fatalf("a container was started for a run whose prepare found a problem")
	}
	mu.Lock()
	down = false
	mu.Unlock()
	r.waitState(id, "waiting_gate", 15*time.Second)
}

// An environment problem that does not come back is asked about with a growing pause, never at the same short beat forever: TV-1 on the owner's instance (2026-11-12) made a run, a network
// and a container every ~20 s with its attempts at 0 for as long as the problem lasted. The pause doubles with each run in a row that was not ready (ReadyRetry, 2x, 4x ...) up to the
// setting backoff_minutes, and the attempts are still not spent.
func TestAnEnvironmentProblemThatLastsIsAskedAgainWithAGrowingPause(t *testing.T) {
	sr := &scriptedReadiness{rep: problem(ready.Environment, "squid_down", "The egress proxy is down (no route). The run is asked again by itself.", "", 0)}
	r := readyRig(t, sr) // ReadyRetry 400 ms
	id := r.card("demo", "env-backoff")
	r.move(id, "build")
	for end := time.Now().Add(20 * time.Second); r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, id) < 3 && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
	// the gap between the 2nd and the 3rd run (the 4th not ready run in a row Blocks the card, notready_block_test.go): at a fixed beat it is ReadyRetry plus a tick (~0.5 s); with the pause doubling it is at least 2x ReadyRetry (0.8 s)
	gap := r.count(`SELECT (extract(epoch FROM max(created_at) FILTER (WHERE rn=3) - max(created_at) FILTER (WHERE rn=2))*1000)::int FROM
		(SELECT created_at, row_number() OVER (ORDER BY id) rn FROM ao.runs WHERE card_id=$1) x`, id)
	if gap < 750 {
		t.Fatalf("the 3rd look came %d ms after the 2nd: the pause does not grow (want >= 750 ms with ReadyRetry 400 ms)", gap)
	}
	// read the counter while the card waits, in one statement: a look in between claims the card (attempts+1) and gives the attempt back when it finds the problem again, so a
	// counter read at any other moment can be that look's, not a spent attempt (the same race as slotsHeld; read alone it failed about one run in five)
	a := -1
	for end := time.Now().Add(10 * time.Second); a < 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		a = r.count(`SELECT COALESCE((SELECT attempts FROM ao.cards WHERE id=$1 AND state='waiting_infra'), -1)`, id)
	}
	if a != 0 {
		t.Fatalf("waiting spent %d attempts (-1: the card was never seen waiting)", a)
	}
}

// slowReadiness is a readiness check that needs `took` to answer and gives up when its context ends: the first check of a fresh install (a cold image, the first provider call).
type slowReadiness struct {
	took time.Duration
	mu   sync.Mutex
	cut  int
}

func (s *slowReadiness) Ready(ctx context.Context, _ contract.WakeSpec) (ready.Report, error) {
	select {
	case <-time.After(s.took):
		return okReport(), nil
	case <-ctx.Done():
		s.mu.Lock()
		s.cut++
		s.mu.Unlock()
		return ready.Report{}, ctx.Err()
	}
}

// Real run 3 (problem 3): the first run of a fresh install failed "The readiness check could not be run (context deadline exceeded)": the check had the bound of one transition (TxTimeout, 15 s) and
// a first check takes longer. It has a bound of its own: a slow check is waited for, and no run is failed for it.
func TestASlowFirstReadinessCheckIsWaitedForNotFailed(t *testing.T) {
	sr := &slowReadiness{took: 1500 * time.Millisecond}
	r := newRig(t, engine.Config{TxTimeout: 500 * time.Millisecond}, func(d *engine.Deps) { d.Ready = sr })
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour {
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	id := r.card("demo", "slowfirst")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 30*time.Second)
	sr.mu.Lock()
	cut := sr.cut
	sr.mu.Unlock()
	if cut != 0 {
		t.Errorf("the readiness check was cut off %d time(s) while it was still working", cut)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='failed'`, id); n != 0 {
		t.Errorf("%d run(s) failed for a check that only needed time", n)
	}
}
