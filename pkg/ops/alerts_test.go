package ops

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// newDB is a migrated database with the system actor and an owner (login "owner") whose ntfy topic is topic ("" = none).
func newDB(t *testing.T, topic string) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, q := range []string{
		`INSERT INTO ao.actors(kind,name) VALUES ('system','system'), ('user','owner'), ('agent','deputy-owner')`,
		`INSERT INTO ao.users(id, login, display_name, role, password_hash, ntfy_topic) SELECT id, 'owner', 'Owner', 'owner', 'x', nullif($1,'') FROM ao.actors WHERE name='owner'`,
	} {
		var args []any
		if strings.Contains(q, "$1") {
			args = append(args, topic)
		}
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return pool
}

func q(t *testing.T, db *pgxpool.Pool, sql string, a ...any) string {
	t.Helper()
	var s string
	if err := db.QueryRow(context.Background(), `SELECT coalesce((`+sql+`)::text,'')`, a...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return s
}

// One open alert per key: a second Raise is a no-op (text unchanged); after Resolve the next Raise is episode 2, a new row. Each change is a history row.
func TestOneOpenPerKeyThenANewEpisode(t *testing.T) {
	db := newDB(t, "")
	s, ctx := Store{DB: db}, context.Background()
	must(t, s.Raise(ctx, 0, "ready.disk", "The disk is 85% full.", "readiness"))
	must(t, s.Raise(ctx, 0, "ready.disk", "The disk is 88% full.", "readiness"))
	if n := q(t, db, `SELECT count(*) FROM ao.alerts`); n != "1" {
		t.Fatalf("an open key raised twice made %s rows", n)
	}
	if x := q(t, db, `SELECT text FROM ao.alerts`); x != "The disk is 85% full." {
		t.Errorf("the open alert's text changed: %q", x)
	}
	must(t, s.Resolve(ctx, "ready.disk"))
	must(t, s.Resolve(ctx, "ready.disk")) // nothing open: no-op
	must(t, s.Raise(ctx, 0, "ready.disk", "The disk is 91% full.", "readiness"))
	if got := q(t, db, `SELECT string_agg(episode::text||':'||(resolved_at IS NULL)::text, ',' ORDER BY id) FROM ao.alerts`); got != "1:false,2:true" {
		t.Fatalf("episodes = %s, want 1 resolved then 2 open", got)
	}
	if got := q(t, db, `SELECT string_agg(action, ',' ORDER BY id) FROM ao.history WHERE kind='infra'`); got != "alert.raised,alert.resolved,alert.raised" {
		t.Errorf("history = %s", got)
	}
	l, err := s.List(ctx)
	must(t, err)
	if len(l) != 2 || !l[0].Open() || l[0].Episode != 2 || l[1].Open() {
		t.Errorf("List: open first, then resolved: %+v", l)
	}
}

// Ack is recorded by who, in history, once; an unknown id says so.
func TestAckIsLogged(t *testing.T) {
	db := newDB(t, "")
	s, ctx := Store{DB: db}, context.Background()
	must(t, s.Raise(ctx, 0, "ci.red", "The last CI run is red.", "ci"))
	l, _ := s.List(ctx)
	must(t, s.Ack(ctx, l[0].ID, "owner"))
	must(t, s.Ack(ctx, l[0].ID, "owner"))
	if got := q(t, db, `SELECT string_agg(a.name||':'||h.summary, ';') FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.action='alert.acked'`); got != "owner:alert ci.red acknowledged by owner" {
		t.Errorf("ack history = %q", got)
	}
	if err := s.Ack(ctx, 999999, "owner"); !errors.Is(err, ErrNoAlert) {
		t.Errorf("ack of no alert: %v", err)
	}
	l, _ = s.List(ctx)
	if l[0].AckedBy != "owner" || l[0].AckedAt == nil || !l[0].Open() {
		t.Errorf("acked alert: %+v", l[0])
	}
}

// Raises of one key at the same time make one open alert and no error; after a resolve, concurrent raises make exactly one next episode.
func TestConcurrentRaiseIsOneEpisode(t *testing.T) {
	db := newDB(t, "")
	s, ctx := Store{DB: db}, context.Background()
	race := func() {
		var wg sync.WaitGroup
		errs := make(chan error, 20)
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); errs <- s.Raise(ctx, 0, "ready.vault", "The vault is sealed.", "readiness") }()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("a concurrent raise failed: %v", err)
			}
		}
	}
	race()
	must(t, s.Resolve(ctx, "ready.vault"))
	race()
	if got := q(t, db, `SELECT string_agg(episode::text||':'||(resolved_at IS NULL)::text, ',' ORDER BY id) FROM ao.alerts`); got != "1:false,2:true" {
		t.Fatalf("episodes after concurrent raises = %s, want 1:false,2:true", got)
	}
	if n := q(t, db, `SELECT count(*) FROM ao.history WHERE action='alert.raised'`); n != "2" {
		t.Errorf("raised history rows = %s, want 2", n)
	}
}

// An owner resolves an open alert by hand: who and why in the alert and in history; an alert that is not open says so.
func TestResolveByHandIsLogged(t *testing.T) {
	db := newDB(t, "")
	s, ctx := Store{DB: db}, context.Background()
	must(t, s.Raise(ctx, 0, "deputy.check:DEMO-3", "The deputy check failed.", "deputy"))
	l, _ := s.List(ctx)
	if err := s.ResolveByHand(ctx, l[0].ID, "owner", ""); err == nil {
		t.Errorf("a resolve by hand without why was taken")
	}
	must(t, s.ResolveByHand(ctx, l[0].ID, "owner", "fixed on the test site by hand"))
	if got := q(t, db, `SELECT a.name||':'||h.summary FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.action='alert.resolved'`); got != "owner:alert deputy.check:DEMO-3 resolved by hand by owner: fixed on the test site by hand" {
		t.Errorf("history = %q", got)
	}
	l, _ = s.List(ctx)
	if l[0].Open() || l[0].ResolvedBy != "owner" || l[0].ResolveNote != "fixed on the test site by hand" {
		t.Errorf("resolved by hand: %+v", l[0])
	}
	if err := s.ResolveByHand(ctx, l[0].ID, "owner", "again"); !errors.Is(err, ErrNoAlert) {
		t.Errorf("resolve of a resolved alert: %v", err)
	}
}

// permErr is a refusal that trying again will not change (as broker.AdminError with a 4xx).
type permErr struct{}

func (permErr) Error() string {
	return "the broker refused /notify (HTTP 422): ntfy refused the message (HTTP 401): unauthorized"
}
func (permErr) Permanent() bool { return true }

// fakeSender records the pushes; fail makes the next n calls fail, perm makes them permanent refusals; delay makes each call slow.
type fakeSender struct {
	mu    sync.Mutex
	sent  []string
	fail  int
	perm  bool
	delay time.Duration
}

func (f *fakeSender) Notify(_ context.Context, title, text string, prio int) error {
	time.Sleep(f.delay)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail > 0 {
		f.fail--
		if f.perm {
			return permErr{}
		}
		return errors.New("the broker's admin socket does not answer")
	}
	f.sent = append(f.sent, title+"|"+strings.SplitN(text, "\n", 2)[0])
	return nil
}

func (f *fakeSender) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.sent) }

// Each new episode is pushed once: a second Once pushes nothing, and after a resolve the next raise (episode 2) is pushed again, not swallowed. No topic and no link go out:
// the broker resolves the topic, and the app has no absolute address of its own.
func TestSecondEpisodeAfterResolveIsPushed(t *testing.T) {
	db := newDB(t, "factory-owner")
	s, ctx := Store{DB: db}, context.Background()
	f := &fakeSender{}
	n := &Notifier{DB: db, Send: f}
	must(t, s.Raise(ctx, 0, "engine.loop", "The engine has not ticked for 75 s.", "engine"))
	must(t, n.Once(ctx))
	must(t, n.Once(ctx))
	if f.count() != 1 {
		t.Fatalf("pushes after one episode: %v", f.sent)
	}
	must(t, s.Resolve(ctx, "engine.loop"))
	must(t, s.Raise(ctx, 0, "engine.loop", "The engine has not ticked for 90 s.", "engine"))
	must(t, n.Once(ctx))
	if f.count() != 2 || f.sent[1] != "Factory alert: engine|The engine has not ticked for 90 s." {
		t.Fatalf("the second episode was not pushed: %v", f.sent)
	}
	if got := q(t, db, `SELECT string_agg(episode::text||':'||attempts::text||':'||(pushed_at IS NOT NULL)::text, ',' ORDER BY id) FROM ao.alerts`); got != "1:1:true,2:1:true" {
		t.Errorf("pushed_at and attempts: %s", got)
	}
}

// A failed push is retried with backoff until it is delivered; the backoff is in the database, so a new notifier (a restart) waits it out too. A permanent refusal is not tried
// again and its words are on the alert. An acknowledged alert is not pushed.
func TestPushRetriesWithBackoffThatSurvivesARestart(t *testing.T) {
	db := newDB(t, "factory-owner")
	s, ctx := Store{DB: db}, context.Background()
	f := &fakeSender{fail: 2}
	now := time.Now().Add(time.Minute) // the notifiers' clock (ahead of the database's, so a row raised a moment ago is due): the backoff is passed by moving it, not by sleeping or by how long a call takes on a loaded box
	clock := func() time.Time { return now }
	n := &Notifier{DB: db, Send: f, Backoff: 300 * time.Millisecond, Now: clock}
	must(t, s.Raise(ctx, 0, "ready.vault", "The vault is sealed.", "readiness"))
	must(t, n.Once(ctx))                                                                         // fails
	must(t, n.Once(ctx))                                                                         // inside the backoff: not tried
	must(t, (&Notifier{DB: db, Send: f, Backoff: 300 * time.Millisecond, Now: clock}).Once(ctx)) // restarted: still inside the backoff
	if a := q(t, db, `SELECT attempts::text||':'||push_error FROM ao.alerts`); a != "1:the broker's admin socket does not answer" {
		t.Fatalf("a retry inside the backoff, or the words lost: %s", a)
	}
	for i := 0; i < 5 && f.count() == 0; i++ {
		now = now.Add(time.Second) // past the backoff (300 ms, then 600 ms)
		must(t, (&Notifier{DB: db, Send: f, Backoff: 300 * time.Millisecond, Now: clock}).Once(ctx))
	}
	if f.count() != 1 {
		t.Fatalf("never delivered: %v", f.sent)
	}
	if got := q(t, db, `SELECT attempts::text||':'||(pushed_at IS NOT NULL)::text||':'||(push_error IS NULL)::text FROM ao.alerts`); got != "3:true:true" {
		t.Errorf("attempts:pushed:no error = %s, want 3:true:true", got)
	}
	if b := n.backoff(20); b != MaxBackoff {
		t.Errorf("backoff is not capped: %v", b)
	}
	// a permanent refusal: given up, in words
	f.fail, f.perm = 1, true
	must(t, s.Raise(ctx, 0, "ready.memory", "The memory service does not answer.", "readiness"))
	must(t, n.Once(ctx))
	f.fail = 0
	l, _ := s.List(ctx)
	if !l[0].GaveUp || !strings.Contains(l[0].PushError, "HTTP 401") || l[0].Attempts != 1 {
		t.Errorf("permanent refusal: %+v", l[0])
	}
	must(t, s.Raise(ctx, 0, "ready.squid", "The egress proxy is down.", "readiness"))
	l, _ = s.List(ctx)
	must(t, s.Ack(ctx, l[0].ID, "owner"))
	must(t, n.Once(ctx))
	if f.count() != 1 {
		t.Errorf("an acknowledged or given-up alert was pushed: %v", f.sent)
	}
}

// A given-up alert becomes due again when the broker's push configuration (server, topic or token: NotifyStatus.Config) differs from the one it was refused under, or when an
// owner says Send again (in history). While the configuration is the same it is not tried again.
func TestGivenUpIsSentAgain(t *testing.T) {
	db := newDB(t, "factory-owner")
	s, ctx := Store{DB: db}, context.Background()
	f := &fakeSender{fail: 1, perm: true}
	var conf sync.Mutex
	sig := "conf-a"
	n := &Notifier{DB: db, Send: f, Config: func(context.Context) (string, error) { conf.Lock(); defer conf.Unlock(); return sig, nil }}
	must(t, s.Raise(ctx, 0, "ready.vault", "The vault is sealed.", "readiness"))
	must(t, n.Once(ctx)) // refused: given up under conf-a
	must(t, n.Once(ctx))
	if l, _ := s.List(ctx); !l[0].GaveUp || f.count() != 0 {
		t.Fatalf("not given up, or tried again under the same configuration: %+v %v", l[0], f.sent)
	}
	conf.Lock()
	sig = "conf-b" // the owner fixed the token (or the server, or the topic)
	conf.Unlock()
	must(t, n.Once(ctx))
	if f.count() != 1 {
		t.Fatalf("the configuration changed, the given-up alert was not sent: %v", f.sent)
	}
	// Send again by an owner: due at once, logged
	f.fail = 1
	must(t, s.Raise(ctx, 0, "ready.squid", "The egress proxy is down.", "readiness"))
	must(t, n.Once(ctx))
	l, _ := s.List(ctx)
	if !l[0].GaveUp {
		t.Fatalf("second alert not given up: %+v", l[0])
	}
	must(t, s.SendAgain(ctx, l[0].ID, "owner"))
	must(t, n.Once(ctx))
	if f.count() != 2 {
		t.Fatalf("Send again did not send: %v", f.sent)
	}
	if h := q(t, db, `SELECT count(*) FROM ao.history WHERE action='alert.sent_again' AND summary LIKE '%owner%'`); h != "1" {
		t.Errorf("Send again not in history: %s", h)
	}
	if err := s.SendAgain(ctx, l[0].ID, "owner"); !errors.Is(err, ErrNoAlert) {
		t.Errorf("Send again of a delivered alert: %v", err)
	}
}

// A claimed batch is sent within its lease: each send is bounded by SendTimeout, so a slow broker cannot let a second notifier claim the same rows while the first still sends.
func TestLeaseCoversABatch(t *testing.T) {
	if time.Duration(Batch)*SendTimeout > Lease {
		t.Fatalf("a batch of %d sends of up to %s each outlasts the %s lease", Batch, SendTimeout, Lease)
	}
}

// Two notifiers over one database, at the same time, with a slow broker: each episode reaches the phone once.
func TestTwoNotifiersPushOnce(t *testing.T) {
	db := newDB(t, "factory-owner")
	s, ctx := Store{DB: db}, context.Background()
	for i := 0; i < 5; i++ {
		must(t, s.Raise(ctx, 0, "k"+strings.Repeat("x", i), "problem", "test"))
	}
	f := &fakeSender{delay: 100 * time.Millisecond}
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := &Notifier{DB: db, Send: f}
			for j := 0; j < 3; j++ {
				if err := n.Once(ctx); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if f.count() != 5 {
		t.Fatalf("5 episodes, two notifiers: %d pushes: %v", f.count(), f.sent)
	}
	if got := q(t, db, `SELECT count(*) FROM ao.alerts WHERE attempts=1 AND pushed_at IS NOT NULL`); got != "5" {
		t.Errorf("rows pushed once each: %s", got)
	}
}

// The Watch raises and resolves from the causes; it resolves only after ClearRounds clear rounds in a row; it leaves a key alone when its cause cannot check.
func TestWatchRaisesResolvesAndLeavesUnknownAlone(t *testing.T) {
	db := newDB(t, "")
	s, ctx := Store{DB: db}, context.Background()
	firing, broken := true, false
	c := Cause{Name: "test", Check: func(context.Context) ([]Signal, error) {
		if broken {
			return nil, errors.New("cannot read")
		}
		return []Signal{{Key: "t.k", Firing: firing, Text: "it is broken"}}, nil
	}}
	w := &Watch{Alerts: s, Causes: []Cause{c}}
	w.Once(ctx)
	broken = true
	firing = false
	w.Once(ctx) // unknown: stays open
	if got := q(t, db, `SELECT count(*) FILTER (WHERE resolved_at IS NULL) FROM ao.alerts`); got != "1" {
		t.Fatalf("an unknown round changed the alert: open=%s", got)
	}
	broken = false
	for i := 1; i <= ClearRounds; i++ {
		w.Once(ctx)
		want := "1/1"
		if i == ClearRounds {
			want = "0/1"
		}
		if got := q(t, db, `SELECT count(*) FILTER (WHERE resolved_at IS NULL AND key='t.k')::text||'/'||count(*) FILTER (WHERE key='t.k')::text FROM ao.alerts`); got != want {
			t.Fatalf("after %d clear rounds: %s, want %s", i, got, want)
		}
	}
}

// Flapping: readings that alternate firing and clear are one episode, not one per flap.
func TestFlappingIsOneEpisode(t *testing.T) {
	db := newDB(t, "")
	s, ctx := Store{DB: db}, context.Background()
	firing := false
	w := &Watch{Alerts: s, Causes: []Cause{{Name: "test", Check: func(context.Context) ([]Signal, error) {
		firing = !firing
		return []Signal{{Key: "t.flap", Firing: firing, Text: "it flaps"}}, nil
	}}}}
	for i := 0; i < 12; i++ {
		w.Once(ctx)
	}
	if got := q(t, db, `SELECT count(*)::text||':'||count(*) FILTER (WHERE resolved_at IS NULL)::text FROM ao.alerts WHERE key='t.flap'`); got != "1:1" {
		t.Fatalf("alternating readings made episodes:open = %s, want 1:1", got)
	}
}

// A cause that cannot check for FailRounds rounds raises ops.check:<cause> in words; it clears once the check runs again.
func TestBlindCauseIsAnAlert(t *testing.T) {
	db := newDB(t, "")
	s, ctx := Store{DB: db}, context.Background()
	broken := true
	w := &Watch{Alerts: s, Causes: []Cause{{Name: "ci", Check: func(context.Context) ([]Signal, error) {
		if broken {
			return nil, errors.New("the code host does not answer")
		}
		return nil, nil
	}}}}
	for i := 1; i < FailRounds; i++ {
		w.Once(ctx)
	}
	if n := q(t, db, `SELECT count(*) FROM ao.alerts`); n != "0" {
		t.Fatalf("raised before %d failed rounds", FailRounds)
	}
	w.Once(ctx)
	if got := q(t, db, `SELECT key||'|'||cause||'|'||text FROM ao.alerts WHERE resolved_at IS NULL`); got != "ops.check:ci|ci|The ci check has not been able to run for 3 rounds, so its problems are neither raised nor cleared: the code host does not answer" {
		t.Fatalf("blind check alert = %q", got)
	}
	broken = false
	for i := 0; i < ClearRounds; i++ {
		w.Once(ctx)
	}
	if n := q(t, db, `SELECT count(*) FROM ao.alerts WHERE resolved_at IS NULL`); n != "0" {
		t.Errorf("the blind check alert did not clear")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Bundle U item 2: with no phone set up (no ntfy topic) nothing is tried and nothing is written on the alert (no attempt, no failure); once the phone is set up the open alert is pushed.
func TestNoPhoneSetUpTriesNothingAndWritesNoFailure(t *testing.T) {
	db := newDB(t, "factory-owner")
	s, ctx := Store{DB: db}, context.Background()
	f := &fakeSender{fail: 99}
	notSetUp := true
	n := &Notifier{DB: db, Send: f, NotSetUp: func(context.Context) bool { return notSetUp }}
	must(t, s.Raise(ctx, 0, "ci.red", "CI is red.", "ci"))
	must(t, n.Once(ctx))
	must(t, n.Once(ctx))
	if got := q(t, db, `SELECT attempts::text||':'||coalesce(push_error,'')||':'||(pushed_at IS NULL)::text FROM ao.alerts`); got != "0::true" {
		t.Fatalf("an alert with no phone set up carries attempts, a failure or a push: %q", got)
	}
	notSetUp, f.fail = false, 0
	must(t, n.Once(ctx))
	if f.count() != 1 {
		t.Fatalf("the alert is pushed once the phone is set up: %v", f.sent)
	}
}

// ResolveBy closes the open alert of a key for the actor who removed what it was about, in words and in history; a key with no open alert is false and writes nothing.
func TestResolveByClosesTheOpenAlertOfAKeyUnderTheActor(t *testing.T) {
	ctx := context.Background()
	db := newDB(t, "")
	s := Store{DB: db}
	var actor int64
	if err := db.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','remover') RETURNING id`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ResolveBy(ctx, "schedule:9", actor, "the schedule was removed"); err != nil || ok {
		t.Fatalf("no alert open: %v %v", ok, err)
	}
	s.Raise(ctx, 0, "schedule:9", "it failed twice", "schedule_failed")
	s.Raise(ctx, 0, "schedule:10", "another", "schedule_failed")
	if ok, err := s.ResolveBy(ctx, "schedule:9", actor, "the schedule was removed"); err != nil || !ok {
		t.Fatalf("open alert: %v %v", ok, err)
	}
	l, _ := s.List(ctx)
	open := 0
	var by, note string
	for _, a := range l {
		if a.Open() {
			open++
		} else if a.Key == "schedule:9" {
			by, note = a.ResolvedBy, a.ResolveNote
		}
	}
	var n int
	var who int64
	db.QueryRow(ctx, `SELECT count(*), coalesce(max(actor_id),0) FROM ao.history WHERE action='alert.resolved' AND summary LIKE '%schedule:9%'`).Scan(&n, &who)
	if open != 1 || by != "remover" || note != "the schedule was removed" || n != 1 || who != actor {
		t.Errorf("open %d by %q note %q history %d by %d", open, by, note, n, who)
	}
	if ok, _ := s.ResolveBy(ctx, "schedule:9", actor, "again"); ok {
		t.Error("a resolved alert resolved again")
	}
}

// A cause the owner muted (setting notify_muted_causes, a list of cause names) is not pushed, and stays raised and listed; the other causes still go out. Unmuted later, the alert
// that is still open is pushed then.
func TestAMutedCauseIsRaisedButNotPushed(t *testing.T) {
	db := newDB(t, "factory-owner")
	s, ctx := Store{DB: db}, context.Background()
	f := &fakeSender{}
	n := &Notifier{DB: db, Send: f}
	must(t, s.Raise(ctx, 0, "backup.failed", "The nightly backup failed at step dump: disk full", "backup"))
	must(t, s.Raise(ctx, 0, "engine.loop", "The engine has not ticked for 75 s.", "engine"))
	_, err := db.Exec(ctx, `INSERT INTO ao.settings(key,value) VALUES ('notify_muted_causes','["backup"]')`)
	must(t, err)
	must(t, n.Once(ctx))
	if f.count() != 1 || !strings.Contains(f.sent[0], "engine") {
		t.Fatalf("pushes with backup muted: %v", f.sent)
	}
	if got := q(t, db, `SELECT count(*) FROM ao.alerts WHERE key='backup.failed' AND resolved_at IS NULL`); got != "1" {
		t.Errorf("the muted alert is not raised: %s", got)
	}
	_, err = db.Exec(ctx, `DELETE FROM ao.settings WHERE key='notify_muted_causes'`)
	must(t, err)
	must(t, n.Once(ctx))
	if f.count() != 2 || !strings.Contains(f.sent[1], "backup") {
		t.Errorf("pushes after unmuting: %v", f.sent)
	}
}
