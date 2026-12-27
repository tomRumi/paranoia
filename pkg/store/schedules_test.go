package store_test

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	dom "agent_orchestrator/pkg/domain/schedules"
	svc "agent_orchestrator/pkg/service/schedules"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

type schedSite struct {
	ctx   context.Context
	pool  *pgxpool.Pool
	svc   *svc.Service
	q     store.ScheduleQueue
	owner int64
}

// scheduleSite is a database with an owner and a deputy-owner agent (the agent a schedule's chat is with).
func scheduleSite(t *testing.T) schedSite {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	owner := dbtest.User(t, ctx, pool, "own", "owner", "x")
	if _, err := pool.Exec(ctx, `WITH a AS (INSERT INTO ao.actors(kind,name) VALUES ('agent','deputy-owner') RETURNING id) INSERT INTO ao.agents(id,name,move_role) SELECT id,'deputy-owner','deputy' FROM a`); err != nil {
		t.Fatal(err)
	}
	return schedSite{ctx, pool, &svc.Service{UoW: store.SchedulesUnit{DB: pool}}, store.ScheduleQueue{DB: pool}, owner}
}

func (s schedSite) add(t *testing.T, name, spec string) int64 {
	t.Helper()
	id, err := s.svc.Create(s.ctx, contract.ActorID(s.owner), dom.Input{Name: name, Prompt: "Do " + name + ".", Spec: spec, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (s schedSite) due(t *testing.T, id int64, ago time.Duration) {
	t.Helper()
	if _, err := s.pool.Exec(s.ctx, `UPDATE ao.schedules SET next_run_at=now()-make_interval(secs => $2) WHERE id=$1`, id, ago.Seconds()); err != nil {
		t.Fatal(err)
	}
}

// The service on Postgres: the same cases as the memfake, plus what only the database holds: a live name is unique case-insensitively, a removed schedule keeps its row and frees its name.
func TestSchedulesServiceOnPostgres(t *testing.T) {
	s := scheduleSite(t)
	id := s.add(t, "Weekly updates", "weekly on monday at 07:00")
	if _, err := s.svc.Create(s.ctx, contract.ActorID(s.owner), dom.Input{Name: "weekly UPDATES", Prompt: "x", Spec: "daily at 06:00", Enabled: true}); err == nil {
		t.Error("a second live schedule with the same name (other case) was accepted")
	}
	if err := s.svc.Update(s.ctx, contract.ActorID(s.owner), id, dom.Input{Name: "Weekly updates", Prompt: "New.", Spec: "daily at 06:30", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	l, err := s.svc.List(s.ctx)
	if err != nil || len(l) != 1 || l[0].Spec != "daily at 06:30" || l[0].Prompt != "New." || !l[0].NextRunAt.After(time.Now()) {
		t.Fatalf("%+v %v", l, err)
	}
	if err := s.svc.Remove(s.ctx, contract.ActorID(s.owner), id); err != nil {
		t.Fatal(err)
	}
	var rows int
	s.pool.QueryRow(s.ctx, `SELECT count(*) FROM ao.schedules WHERE removed_at IS NOT NULL`).Scan(&rows)
	if l, _ := s.svc.List(s.ctx); len(l) != 0 || rows != 1 {
		t.Errorf("after remove: %d listed, %d tombstones", len(l), rows)
	}
	s.add(t, "Weekly updates", "daily at 06:00") // the name is free again
	var n int
	var last string
	s.pool.QueryRow(s.ctx, `SELECT count(*), max(summary) FROM ao.history WHERE action LIKE 'schedules.%'`).Scan(&n, &last)
	if n != 4 {
		t.Errorf("%d history rows, want create, update, remove, create", n)
	}
}

// A due schedule is claimed once: the claim moves its next run to the first time after now in the same transaction, makes its chat (origin schedule_id, title the name), and marks it running.
// A window missed for days is one claim, not one per window.
func TestAClaimMovesTheNextRunAndMakesTheChat(t *testing.T) {
	s := scheduleSite(t)
	id := s.add(t, "Security review", "every 6 hours")
	s.due(t, id, 10*24*time.Hour) // the app was down for ten days: 40 windows missed
	now := time.Now().UTC()
	got, err := s.q.Claim(s.ctx, now, 10)
	if err != nil || len(got) != 1 || got[0].ID != id || got[0].ChatID == 0 || got[0].Cannot != "" || got[0].Prompt != "Do Security review." {
		t.Fatalf("%+v %v", got, err)
	}
	var next time.Time
	var status, title string
	var origin int64
	s.pool.QueryRow(s.ctx, `SELECT s.next_run_at, s.last_status FROM ao.schedules s WHERE id=$1`, id).Scan(&next, &status)
	s.pool.QueryRow(s.ctx, `SELECT title, schedule_id FROM ao.chats WHERE id=$1`, got[0].ChatID).Scan(&title, &origin)
	if want := "Security review · " + now.Format("2006-01-02 15:04") + " UTC"; !next.After(now) || next.Sub(now) > 6*time.Hour+time.Minute || status != "running" || title != want || origin != id {
		t.Errorf("next %s (now %s) status %s chat %q origin %d", next, now, status, title, origin)
	}
	if again, err := s.q.Claim(s.ctx, now, 10); err != nil || len(again) != 0 {
		t.Errorf("a second claim at the same time took %+v %v: the missed windows fired again", again, err)
	}
	// it is not claimed again while its run goes on, even when its next time comes
	if again, _ := s.q.Claim(s.ctx, now.Add(7*time.Hour), 10); len(again) != 0 {
		t.Errorf("claimed while running: %+v", again)
	}
	if _, err := s.q.Finish(s.ctx, id, dom.Result{Status: dom.OK, Note: "answered"}); err != nil {
		t.Fatal(err)
	}
	// the schedule is renamed meanwhile: the firings that were made keep the title they had
	if err := s.svc.Update(s.ctx, contract.ActorID(s.owner), id, dom.Input{Name: "Daily security review", Prompt: "Review.", Spec: "every 6 hours", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// once it has ended, the windows it missed are gone: nothing is due at the same moment, and the next firing is at its next time, in the same chat
	if again, _ := s.q.Claim(s.ctx, now, 10); len(again) != 0 {
		t.Errorf("a missed window fired again after the run ended: %+v", again)
	}
	// each firing is a chat of its own (a fresh workspace and session), also marked with the schedule; the schedule links the latest
	later := now.Add(7 * time.Hour)
	again, err := s.q.Claim(s.ctx, later, 10)
	if err != nil || len(again) != 1 || again[0].ChatID == 0 || again[0].ChatID == got[0].ChatID {
		t.Fatalf("the next firing: %+v %v, want a chat other than %d", again, err, got[0].ChatID)
	}
	var first, second string
	var origin2 int64
	s.pool.QueryRow(s.ctx, `SELECT title FROM ao.chats WHERE id=$1`, got[0].ChatID).Scan(&first)
	s.pool.QueryRow(s.ctx, `SELECT title, schedule_id FROM ao.chats WHERE id=$1`, again[0].ChatID).Scan(&second, &origin2)
	if first != title || second != "Daily security review · "+later.Format("2006-01-02 15:04")+" UTC" || origin2 != id {
		t.Errorf("titles %q then %q (origin %d)", first, second, origin2)
	}
	if l, _ := s.svc.List(s.ctx); len(l) != 1 || l[0].ChatID != again[0].ChatID {
		t.Errorf("the schedule links chat %v, want the latest %d", l, again[0].ChatID)
	}
}

// Two claimers over the same due schedules never take one twice, and every one is taken (FOR UPDATE SKIP LOCKED): eight claimers racing for 30 schedules.
func TestTwoClaimersNeverDoubleFire(t *testing.T) {
	s := scheduleSite(t)
	const n = 30
	for i := 0; i < n; i++ {
		id := s.add(t, "task "+string(rune('a'+i%26))+string(rune('a'+i/26)), "every 1 hour")
		s.due(t, id, time.Hour)
	}
	var mu sync.Mutex
	var taken []int64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for {
				got, err := s.q.Claim(s.ctx, time.Now().UTC(), 3)
				if err != nil {
					t.Error(err)
					return
				}
				if len(got) == 0 {
					return
				}
				mu.Lock()
				for _, c := range got {
					taken = append(taken, c.ID)
				}
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	sort.Slice(taken, func(i, j int) bool { return taken[i] < taken[j] })
	if len(taken) != n {
		t.Fatalf("%d claims for %d schedules: %v", len(taken), n, taken)
	}
	for i := 1; i < len(taken); i++ {
		if taken[i] == taken[i-1] {
			t.Fatalf("schedule %d was claimed twice", taken[i])
		}
	}
}

// A schedule that is off, removed or not yet due is not claimed; a switch-off is kept across a claim of the others.
func TestOnlyWhatIsDueAndOnIsClaimed(t *testing.T) {
	s := scheduleSite(t)
	off, gone, later, ok := s.add(t, "off", "every 1 hour"), s.add(t, "gone", "every 1 hour"), s.add(t, "later", "every 1 hour"), s.add(t, "ok", "every 1 hour")
	s.due(t, off, time.Hour)
	s.due(t, gone, time.Hour)
	s.due(t, ok, time.Hour)
	by := contract.ActorID(s.owner)
	s.svc.SetEnabled(s.ctx, by, off, false)
	s.pool.Exec(s.ctx, `UPDATE ao.schedules SET next_run_at=now()-interval '1 hour' WHERE id=$1`, off) // switched off, and its time has come
	s.svc.Remove(s.ctx, by, gone)
	got, err := s.q.Claim(s.ctx, time.Now().UTC(), 10)
	if err != nil || len(got) != 1 || got[0].ID != ok {
		t.Fatalf("claimed %+v %v, want only %d (not %d off, %d gone, %d later)", got, err, ok, off, gone, later)
	}
}

// Finish: a failure adds to the failures in a row, a success clears them, an interruption leaves them; Recover ends a run the last process left going as interrupted.
func TestFinishCountsFailuresInARow(t *testing.T) {
	s := scheduleSite(t)
	id := s.add(t, "check", "every 1 hour")
	streak := func(r dom.Result) int {
		f, err := s.q.Finish(s.ctx, id, r)
		if err != nil || f.Name != "check" {
			t.Fatal(f, err)
		}
		return f.Streak
	}
	if g := streak(dom.Result{Status: dom.Failed, Note: "a"}); g != 1 {
		t.Errorf("first failure: %d", g)
	}
	if g := streak(dom.Result{Status: dom.Interrupted, Note: "stop"}); g != 1 {
		t.Errorf("an interruption changed the streak: %d", g)
	}
	if g := streak(dom.Result{Status: dom.Failed, Note: "b"}); g != 2 {
		t.Errorf("second failure: %d", g)
	}
	if g := streak(dom.Result{Status: dom.OK}); g != 0 {
		t.Errorf("a success: %d", g)
	}
	s.due(t, id, time.Hour)
	s.q.Claim(s.ctx, time.Now().UTC(), 1)
	if n, err := s.q.Recover(s.ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	l, _ := s.svc.List(s.ctx)
	if l[0].LastStatus != dom.Interrupted || l[0].FailStreak != 0 {
		t.Errorf("%+v", l[0])
	}
}

// With no deputy-owner agent a claim still moves the schedule on and says why it cannot run, in words, so the loop ends it failed instead of claiming it at every tick.
func TestAClaimWithoutTheDeputyOwnerSaysSo(t *testing.T) {
	s := scheduleSite(t)
	s.pool.Exec(s.ctx, `UPDATE ao.agents SET archived_at=now() WHERE name='deputy-owner'`)
	id := s.add(t, "x", "every 1 hour")
	s.due(t, id, time.Hour)
	got, err := s.q.Claim(s.ctx, time.Now().UTC(), 1)
	if err != nil || len(got) != 1 || got[0].Cannot == "" || got[0].ChatID != 0 {
		t.Fatalf("%+v %v", got, err)
	}
}

// The row of a duty is made once ever, a claim names the duty, an edit keeps its text, and a removed one is not made again.
func TestADutyIsStoredOnceAndKeepsItsText(t *testing.T) {
	s := scheduleSite(t)
	add := func() {
		t.Helper()
		if err := s.q.AddDuty(s.ctx, dom.DutyMemory, "Memory curation", "What it does.", "daily at 04:17", time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	add()
	add()
	l, err := s.svc.List(s.ctx)
	if err != nil || len(l) != 1 || l[0].Duty != dom.DutyMemory || !l[0].Enabled || l[0].Spec != "daily at 04:17" {
		t.Fatalf("%+v %v", l, err)
	}
	by := contract.ActorID(s.owner)
	if err := s.svc.Update(s.ctx, by, l[0].ID, dom.Input{Name: "Curation", Prompt: "Do something else.", Spec: "daily at 05:00", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	s.due(t, l[0].ID, time.Hour)
	got, err := s.q.Claim(s.ctx, time.Now().UTC(), 10)
	if err != nil || len(got) != 1 || got[0].Duty != dom.DutyMemory || got[0].Prompt != "What it does." {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.q.Finish(s.ctx, l[0].ID, dom.Result{Status: dom.OK}); err != nil {
		t.Fatal(err)
	}
	if err := s.svc.Remove(s.ctx, by, l[0].ID); err != nil {
		t.Fatal(err)
	}
	add()
	if l, _ := s.svc.List(s.ctx); len(l) != 0 {
		t.Errorf("a removed duty came back: %+v", l)
	}
}
