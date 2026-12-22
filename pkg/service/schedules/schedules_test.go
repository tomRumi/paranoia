package schedules_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	dom "agent_orchestrator/pkg/domain/schedules"
	svc "agent_orchestrator/pkg/service/schedules"
	"agent_orchestrator/pkg/service/schedules/memfake"
)

const (
	owner contract.ActorID = 7
	do    contract.ActorID = 9
)

var now = time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC)

type alerts struct {
	open  map[string]bool
	calls []string
	err   error
}

func (a *alerts) ResolveBy(_ context.Context, key string, by int64, why string) (bool, error) {
	a.calls = append(a.calls, fmt.Sprintf("%s|%d|%s", key, by, why))
	was := a.open[key]
	delete(a.open, key)
	return was, a.err
}

func setup() (*svc.Service, *memfake.Store) {
	st := memfake.New()
	return &svc.Service{UoW: st, Now: func() time.Time { return now }, Alerts: &alerts{open: map[string]bool{}}}, st
}

var weekly = dom.Input{Name: "Updates", Prompt: "Check for image and harness updates.", Spec: "weekly on monday at 07:00", Enabled: true}

func refused(t *testing.T, err error, code int, want string) {
	t.Helper()
	var r contract.Refusal
	if !errors.As(err, &r) || r.Code != code || !strings.Contains(r.Text, want) {
		t.Fatalf("want a %d refusal with %q, got %v", code, want, err)
	}
}

func TestCreateStoresTheCanonicalScheduleItsNextRunAndOneHistoryRow(t *testing.T) {
	s, st := setup()
	in := weekly
	in.Spec = "Weekly on MON at 7:00"
	id, err := s.Create(context.Background(), do, in)
	if err != nil || id == 0 {
		t.Fatal(id, err)
	}
	got := st.All()
	if len(got) != 1 || got[0].Spec != "weekly on monday at 07:00" || got[0].CreatedBy != int64(do) || !got[0].Enabled {
		t.Fatalf("%+v", got)
	}
	if want := time.Date(2026, 12, 14, 7, 0, 0, 0, time.UTC); !got[0].NextRunAt.Equal(want) {
		t.Errorf("next run %s, want %s", got[0].NextRunAt, want)
	}
	h := st.History()
	if len(h) != 1 || h[0].Actor != int64(do) || h[0].Action != "schedules.create" || !strings.Contains(h[0].Summary, "Updates") || !strings.Contains(h[0].Summary, "weekly on monday at 07:00") {
		t.Errorf("history %+v", h)
	}
}

func TestEveryWriteNeedsAnActorAndARefusedOneChangesNothing(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	id, _ := s.Create(ctx, owner, weekly)
	before := len(st.History())
	for name, err := range map[string]error{
		"create": func() error { _, e := s.Create(ctx, 0, weekly); return e }(),
		"update": s.Update(ctx, 0, id, weekly),
		"enable": s.SetEnabled(ctx, 0, id, false),
		"remove": s.Remove(ctx, 0, id),
		"badspec": func() error {
			in := weekly
			in.Name = "x"
			in.Spec = "often"
			_, e := s.Create(ctx, owner, in)
			return e
		}(),
		"noname":  func() error { in := weekly; in.Name = ""; _, e := s.Create(ctx, owner, in); return e }(),
		"same":    func() error { _, e := s.Create(ctx, owner, weekly); return e }(),
		"missing": s.Update(ctx, owner, 99, weekly),
	} {
		var r contract.Refusal
		if !errors.As(err, &r) {
			t.Errorf("%s: not refused: %v", name, err)
		}
	}
	if len(st.History()) != before || len(st.All()) != 1 {
		t.Errorf("a refusal changed something: %d history rows, %d schedules", len(st.History()), len(st.All()))
	}
	_, err := s.Create(ctx, owner, weekly)
	refused(t, err, 409, "exists already")
	refused(t, s.Update(ctx, owner, 99, weekly), 404, "no such schedule")
}

func TestUpdateRecomputesTheNextRunOnlyWhenTheScheduleChanged(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	id, _ := s.Create(ctx, owner, weekly)
	first := st.All()[0].NextRunAt
	in := weekly
	in.Prompt = "A new prompt."
	if err := s.Update(ctx, owner, id, in); err != nil {
		t.Fatal(err)
	}
	if got := st.All()[0]; !got.NextRunAt.Equal(first) || got.Prompt != "A new prompt." {
		t.Errorf("a prompt change moved the next run: %+v", got)
	}
	in.Spec = "daily at 06:30"
	if err := s.Update(ctx, owner, id, in); err != nil {
		t.Fatal(err)
	}
	if got := st.All()[0]; !got.NextRunAt.Equal(time.Date(2026, 12, 13, 6, 30, 0, 0, time.UTC)) || got.Spec != "daily at 06:30" {
		t.Errorf("%+v", got)
	}
	h := st.History()
	if h[len(h)-1].Action != "schedules.update" || h[len(h)-1].Actor != int64(owner) {
		t.Errorf("history %+v", h)
	}
}

func TestSwitchingOffAndOnKeepsTheScheduleAndCountsFromNowOnReturn(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	id, _ := s.Create(ctx, owner, weekly)
	if err := s.SetEnabled(ctx, owner, id, false); err != nil || st.All()[0].Enabled {
		t.Fatal(err, st.All())
	}
	later := now.Add(10 * 24 * time.Hour)
	s.Now = func() time.Time { return later }
	if err := s.SetEnabled(ctx, owner, id, true); err != nil {
		t.Fatal(err)
	}
	got := st.All()[0]
	if !got.Enabled || !got.NextRunAt.After(later) {
		t.Errorf("a switch-on left the next run in the past: %+v", got)
	}
	acts := []string{}
	for _, h := range st.History() {
		acts = append(acts, h.Action)
	}
	if strings.Join(acts, ",") != "schedules.create,schedules.disable,schedules.enable" {
		t.Errorf("history %v", acts)
	}
}

func TestRemoveEndsItAndFreesTheName(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	id, _ := s.Create(ctx, owner, weekly)
	if err := s.Remove(ctx, owner, id); err != nil || len(st.All()) != 0 {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, owner, weekly); err != nil {
		t.Errorf("the name of a removed schedule is not free: %v", err)
	}
	refused(t, s.Remove(ctx, owner, id), 404, "no such schedule")
	if h := st.History(); h[1].Action != "schedules.remove" || !strings.Contains(h[1].Summary, "Updates") {
		t.Errorf("history %+v", h)
	}
}

func TestListIsReadOnly(t *testing.T) {
	s, _ := setup()
	ctx := context.Background()
	s.Create(ctx, owner, weekly)
	l, err := s.List(ctx)
	if err != nil || len(l) != 1 {
		t.Fatal(l, err)
	}
}

// Removing a schedule resolves its own open alert (the key of the schedule), as the one who removed it, so no orphan stays; a schedule with no open alert resolves nothing and says nothing.
// A failure to resolve is told in words: the schedule is gone either way.
func TestRemoveResolvesItsOwnOpenAlertAndNoOthers(t *testing.T) {
	s, st := setup()
	a := s.Alerts.(*alerts)
	ctx := context.Background()
	id, _ := s.Create(ctx, owner, weekly)
	other := weekly
	other.Name = "Other"
	id2, _ := s.Create(ctx, owner, other)
	a.open[dom.AlertKey(id)], a.open[dom.AlertKey(id2)] = true, true
	if err := s.Remove(ctx, owner, id); err != nil {
		t.Fatal(err)
	}
	if a.open[dom.AlertKey(id)] || !a.open[dom.AlertKey(id2)] || len(a.calls) != 1 || !strings.HasPrefix(a.calls[0], "schedule:1|7|") || !strings.Contains(a.calls[0], "removed") {
		t.Errorf("open %v calls %v", a.open, a.calls)
	}
	a.err = errors.New("db down")
	err := s.Remove(ctx, owner, id2)
	if err == nil || !strings.Contains(err.Error(), "alert") || len(st.All()) != 0 {
		t.Errorf("a failed resolve: %v, schedules left %d", err, len(st.All()))
	}
}
