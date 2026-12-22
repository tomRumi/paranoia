package settings_test

import (
	"context"
	"testing"
)

// The "allowed after research without confirmation" switches (slice 10C): a missing row is off, the owner's save writes the row and a history row, a free class (cards) or a name that is
// none is refused, and the read is live.
func TestAfterResearchSwitchesDefaultOffSaveWithHistoryAndReadLive(t *testing.T) {
	s, st := setup()
	ctx := context.Background()
	for _, n := range []string{"setup", "integrations", "agents", "environments", "schedules", "updates", "toolservers"} {
		if on, err := s.AfterResearch(ctx, n); err != nil || on {
			t.Fatalf("%s: on %v err %v; a missing row is off", n, on, err)
		}
	}
	if err := s.SetAfterResearch(ctx, owner, "toolservers", true); err != nil {
		t.Fatal(err)
	}
	if st.Row("deputy_after_research_toolservers") != "true" || len(st.History()) != 1 || st.History()[0].Actor != int64(owner) || st.History()[0].Action != "settings.deputy_after_research" {
		t.Errorf("row %q history %+v", st.Row("deputy_after_research_toolservers"), st.History())
	}
	if on, _ := s.AfterResearch(ctx, "toolservers"); !on {
		t.Error("the switch was written but not read")
	}
	st.Set("deputy_after_research_toolservers", "false")
	if on, _ := s.AfterResearch(ctx, "toolservers"); on {
		t.Error("a cached switch")
	}
	if m, _ := s.AfterResearchAll(ctx); len(m) != 12 || m["toolservers"] {
		t.Errorf("all %v", m)
	}
	refused(t, s.SetAfterResearch(ctx, owner, "cards", true), 400, "no such")
	refused(t, s.SetAfterResearch(ctx, 0, "setup", true), 400, "actor")
	if _, err := s.AfterResearch(ctx, "cards"); err == nil {
		t.Error("a free class was read as a switch")
	}
}
