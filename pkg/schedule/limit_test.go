package schedule_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/contract"
	dom "agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/pkg/hold"
	"agent_orchestrator/pkg/schedule"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/seed/seedtest"
	svc "agent_orchestrator/pkg/service/schedules"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

// site is one scheduled task, due now, on the real store, with a loop on a clock the test sets. The list reads the wall clock, so the test's clock starts there.
type site struct {
	t          *testing.T
	ctx        context.Context
	pool       *pgxpool.Pool
	svc        *svc.Service
	f          *firer
	al         *alerts
	loop       *schedule.Loop
	now        time.Time
	id         int64
	by         contract.ActorID
	unattended bool
}

func newSite(t *testing.T) *site {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := seed.Apply(ctx, pool, "../../seed", seed.Options{ProjectsDir: "../../ci/fixtures/projects", HarnessDir: t.TempDir(), ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	seedtest.Owner(t, pool)
	s := &site{t: t, ctx: ctx, pool: pool, svc: &svc.Service{UoW: store.SchedulesUnit{DB: pool}}, f: &firer{res: ran}, al: &alerts{}, now: time.Now(), unattended: true,
		by: contract.ActorID(dbtest.User(t, ctx, pool, "own", "owner", "x"))}
	s.exec(`UPDATE ao.schedules SET enabled=false`)
	if s.id, err = s.svc.Create(ctx, s.by, dom.Input{Name: "Updates", Prompt: "Do the task.", Spec: "daily at 06:30", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	s.due()
	s.start()
	return s
}

// start is the app starting on the database: a new loop, after Recover.
func (s *site) start() {
	s.t.Helper()
	q := store.ScheduleQueue{DB: s.pool}
	if _, err := q.Recover(s.ctx); err != nil {
		s.t.Fatal(err)
	}
	s.loop = &schedule.Loop{Q: q, F: s.f, Alerts: s.al, Limit: hold.Agent{DB: s.pool, Name: "deputy-owner"}, Now: func() time.Time { return s.now },
		Unattended: func(context.Context) (bool, error) { return s.unattended, nil }}
}

func (s *site) exec(q string, args ...any) {
	s.t.Helper()
	if _, err := s.pool.Exec(s.ctx, q, args...); err != nil {
		s.t.Fatalf("%s: %v", q, err)
	}
}

func (s *site) due() {
	s.exec(`UPDATE ao.schedules SET next_run_at=$2 WHERE id=$1`, s.id, s.now.Add(-time.Minute))
}

func (s *site) tick() int {
	s.t.Helper()
	n, err := s.loop.Tick(s.ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	s.loop.Wait()
	return n
}

func (s *site) row() dom.Schedule {
	s.t.Helper()
	l, err := s.svc.List(s.ctx)
	if err != nil {
		s.t.Fatal(err)
	}
	for _, x := range l {
		if x.ID == s.id {
			return x
		}
	}
	s.t.Fatal("no task")
	return dom.Schedule{}
}

func (s *site) held(until time.Time, timed bool) {
	s.exec(`UPDATE ao.providers SET hold_since=$1, hold_until=$2, hold_timed=$3, hold_kind='session limit', hold_seen=$4`, s.now.Add(-time.Hour), until, timed, s.now)
}

// ran is a run that ended well and left no run row to point at.
func ran(int) (chat.Result, error) { return chat.Result{Status: "ok", Note: "done"}, nil }

// cut makes the next runs end on the model's limit; a zero until: a plain overload, with no hold.
func (s *site) cut(until time.Time) {
	s.f.res = func(int) (chat.Result, error) {
		if !until.IsZero() {
			s.held(until, true)
		}
		return chat.Result{Status: "failed", Note: "the harness exited with code 12", Limited: true}, nil
	}
}

func TestATaskDueWhileHeldRunsOnceAfter(t *testing.T) {
	s := newSite(t)
	s.held(s.now.Add(30*time.Hour), true)
	s.exec(`UPDATE ao.providers SET hold_seen='epoch'`)
	if n := s.tick(); n != 0 {
		t.Fatal(n)
	}
	var seen bool
	s.pool.QueryRow(s.ctx, `SELECT bool_or(hold_seen>'epoch') FROM ao.providers`).Scan(&seen)
	if w := s.row().Waiting; !seen || !strings.HasPrefix(w, "Waits for the model's limit. ") || !strings.Contains(w, "goes on at") {
		t.Errorf("held: seen %v, the list says %q", seen, w)
	}
	s.now = s.now.Add(25 * time.Hour) // its normal time has passed once
	s.start()
	if n := s.tick(); n != 0 {
		t.Fatal(n)
	}
	s.now = s.now.Add(6 * time.Hour)
	if n, m := s.tick(), s.tick(); n != 1 || m != 0 || len(s.f.texts) != 1 {
		t.Fatalf("after the hold: %d then %d, %d runs", n, m, len(s.f.texts))
	}
	r := s.row()
	if r.LastStatus != dom.OK || !r.NextRunAt.After(s.now) || r.FailStreak != 0 || s.f.texts[0] != "Do the task." || len(s.al.raised) != 0 {
		t.Errorf("%+v %q %v", r, s.f.texts, s.al.raised)
	}
}

func TestATaskCutByTheLimitRunsAgainOnceItEnds(t *testing.T) {
	s := newSite(t)
	s.cut(s.now.Add(time.Hour))
	started := s.now
	s.tick()
	r := s.row()
	if r.LastStatus != dom.Interrupted || r.LimitRuns != 1 || r.FailStreak != 0 || len(s.al.raised) != 0 || !strings.HasPrefix(r.Waiting, "Waits for the model's limit. ") {
		t.Fatalf("%+v %v", r, s.al.raised)
	}
	s.now = s.now.Add(59 * time.Minute)
	s.start()
	if n := s.tick(); n != 0 || s.row().LimitRuns != 1 {
		t.Fatalf("during the hold: %d, count %d", n, s.row().LimitRuns)
	}
	s.f.res = ran
	s.now = s.now.Add(2 * time.Minute)
	if n, m := s.tick(), s.tick(); n != 1 || m != 0 {
		t.Fatal(n, m)
	}
	r = s.row()
	if r.LastStatus != dom.OK || r.LimitRuns != 0 || !r.NextRunAt.After(s.now) || r.Waiting != "" {
		t.Errorf("%+v", r)
	}
	for _, want := range []string{"Do the task.\n\nAn earlier run of this task, started on " + started.UTC().Format("2006-01-02 15:04 UTC"), "cut off by the model's limit", "do not file the same card twice"} {
		if !strings.Contains(s.f.texts[1], want) {
			t.Errorf("the repeated run is not told %q: %q", want, s.f.texts[1])
		}
	}
}

func TestATaskCutByAnOverloadRunsAgainAfterTheBackOff(t *testing.T) {
	s := newSite(t)
	s.cut(time.Time{})
	s.tick()
	if r := s.row(); r.LastStatus != dom.Interrupted || !strings.HasPrefix(r.Waiting, "Waits for the model: tried again at ") || !strings.Contains(r.LastNote, "overloaded, tried again at") {
		t.Errorf("%+v", r)
	}
	s.f.res = ran
	s.now = s.now.Add(4 * time.Minute)
	if n := s.tick(); n != 0 {
		t.Fatal("before the back-off")
	}
	s.now = s.now.Add(2 * time.Minute)
	if n := s.tick(); n != 1 {
		t.Fatal("after the back-off", n)
	}
}

func TestTheThirdLimitRunInARowFailsTheTask(t *testing.T) {
	s := newSite(t)
	s.cut(time.Time{})
	for range 3 {
		if n := s.tick(); n != 1 {
			t.Fatal(n)
		}
		s.start()
		s.now = s.now.Add(10 * time.Minute)
	}
	r := s.row()
	if r.LastStatus != dom.Failed || r.FailStreak != 1 || r.LimitRuns != 0 || r.Waiting != "" || !strings.Contains(r.LastNote, "limit") || r.NextRunAt.Sub(s.now) < 0 {
		t.Fatalf("%+v", r)
	}
	if n := s.tick(); n != 0 {
		t.Fatal("a fourth run")
	}
	s.now = r.NextRunAt.Add(time.Minute) // its next normal time: a new count
	if n := s.tick(); n != 1 || s.row().LimitRuns != 1 || s.row().LastStatus != dom.Interrupted {
		t.Fatalf("%d %+v", n, s.row())
	}
}

func TestAnEditCountsAnewOnlyWithANewNextTimeAndARestartMidRunClearsTheCount(t *testing.T) {
	s := newSite(t)
	s.cut(time.Time{})
	s.tick()
	change := func(name, spec string) {
		t.Helper()
		if err := s.svc.Update(s.ctx, s.by, s.id, dom.Input{Name: name, Prompt: "New.", Spec: spec, Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	change("Renamed", "daily at 06:30")
	if n := s.row().LimitRuns; n != 1 {
		t.Errorf("after a rename: %d", n)
	}
	change("Renamed", "daily at 07:30")
	if n := s.row().LimitRuns; n != 0 {
		t.Errorf("after a new schedule: %d", n)
	}
	s.exec(`UPDATE ao.schedules SET limit_runs=2`)
	for _, on := range []bool{false, true} {
		if err := s.svc.SetEnabled(s.ctx, s.by, s.id, on); err != nil {
			t.Fatal(err)
		}
		if w := s.row().Waiting; !on && w != "" {
			t.Errorf("a task that is off waits: %q", w)
		}
	}
	if n := s.row().LimitRuns; n != 0 {
		t.Errorf("after off and on: %d", n)
	}
	s.exec(`UPDATE ao.schedules SET limit_runs=2, last_status='running', next_run_at=now()-interval '1 minute'`)
	s.held(s.now.Add(time.Hour), true)
	if w := s.row().Waiting; w != "" {
		t.Errorf("a running task waits: %q", w)
	}
	s.start()
	if n := s.row().LimitRuns; n != 0 {
		t.Errorf("after a restart while it ran: %d", n)
	}
}

// On an expired hold without a time one run goes first. A task that will not start must not take that place from the others.
func TestOnlyATaskThatStartsProbesTheLimit(t *testing.T) {
	for _, unattended := range []bool{false, true} {
		s := newSite(t)
		s.unattended = unattended
		s.held(s.now.Add(-time.Minute), false)
		s.tick()
		var moved bool
		s.pool.QueryRow(s.ctx, `SELECT bool_or(hold_until>$1) FROM ao.providers`, s.now).Scan(&moved)
		if moved != unattended {
			t.Errorf("unattended %v: the hold was tried: %v", unattended, moved)
		}
	}
}
