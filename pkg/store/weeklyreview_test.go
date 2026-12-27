package store_test

import (
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	dom "agent_orchestrator/pkg/domain/schedules"
	"agent_orchestrator/pkg/review"
)

// The weekly review is seeded once ever (scheduleSite has no memory server): a second start adds no second one, keeps an edited one, and brings back neither an off nor a removed one.
func TestTheWeeklyReviewIsSeededOnce(t *testing.T) {
	s := scheduleSite(t)
	other := s.add(t, "Weekly updates", "weekly on monday at 07:00") // an install that has tasks already gets it too
	seed := func() {
		t.Helper()
		if err := s.q.AddDuty(s.ctx, dom.DutyReview, review.Name, review.Prompt, review.Spec, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	reviews := func() (out []dom.Schedule) {
		t.Helper()
		all, err := s.svc.List(s.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range all {
			if x.Duty == dom.DutyReview {
				out = append(out, x)
			} else if x.ID != other {
				t.Errorf("an unexpected task: %+v", x)
			}
		}
		return
	}
	seed()
	got := reviews()
	if len(got) != 1 || !got[0].Enabled || got[0].Prompt != review.Prompt || got[0].Spec != review.Spec {
		t.Fatalf("seeded: %+v", got)
	}
	id := got[0].ID
	if err := s.svc.Update(s.ctx, contract.ActorID(s.owner), id, dom.Input{Name: "My review", Prompt: "Mine.", Spec: "daily at 06:00"}); err != nil {
		t.Fatal(err)
	}
	seed()
	if got := reviews(); len(got) != 1 || got[0].Prompt != "Mine." || got[0].Name != "My review" || got[0].Enabled {
		t.Errorf("edited and off, after another start: %+v", got)
	}
	if err := s.svc.Remove(s.ctx, contract.ActorID(s.owner), id); err != nil {
		t.Fatal(err)
	}
	seed()
	if got := reviews(); len(got) != 0 {
		t.Errorf("a removed one came back: %+v", got)
	}
}
