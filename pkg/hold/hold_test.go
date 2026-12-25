package hold

import (
	"testing"
	"time"
)

func TestResetReadsTheTimeTheProviderNames(t *testing.T) {
	now := time.Date(2026, 12, 24, 1, 14, 0, 0, time.UTC)
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, time.UTC) }
	for _, c := range []struct {
		l    Limit
		now  time.Time
		want time.Time // zero: no time
	}{
		{Limit{Text: "You've hit your session limit · resets 1:40am (UTC)"}, now, at(24, 1, 40)},
		{Limit{Text: "resets 1:40am (UTC)"}, at(24, 1, 40).Add(5 * time.Second), at(24, 1, 40).Add(5 * time.Second)}, // just passed: now
		{Limit{Text: "resets 1am (UTC)"}, at(24, 23, 0), at(25, 1, 0)},
		{Limit{Text: "resets 11:50pm (UTC)"}, at(24, 0, 10), at(24, 0, 10)},
		{Limit{Text: "resets 12:30pm (UTC)"}, now, at(24, 12, 30)},
		{Limit{Text: "resets Dec 27, 1am (UTC)"}, now, at(27, 1, 0)},
		{Limit{Text: "resets Jan 2, 2027, 3pm (UTC)"}, at(30, 0, 0), time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC)},
		{Limit{Text: "resets Jan 2, 3pm (UTC)"}, at(30, 0, 0), time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC)},
		{Limit{Text: "resets 2:40am (Europe/Berlin)"}, now, at(24, 1, 40)},
		{Limit{Text: "resets 2:40am (XYZ)"}, now, time.Time{}},
		{Limit{Text: "Claude AI usage limit reached|1798080000"}, time.Unix(1798070000, 0), time.Unix(1798080000, 0)},
		{Limit{ResetsAt: at(24, 3, 0).Unix(), Text: "resets 9pm (UTC)"}, now, at(24, 3, 0)},
		{Limit{ResetsAt: at(24, 0, 0).Add(30 * 24 * time.Hour).Unix()}, now, time.Time{}}, // further than any window
		{Limit{Text: "You've hit your monthly spend limit."}, now, time.Time{}},
	} {
		got, ok := c.l.Reset(c.now)
		if ok == c.want.IsZero() || ok && !got.Equal(c.want) {
			t.Errorf("%q %d at %s: %s %v, want %s", c.l.Text, c.l.ResetsAt, c.now, got, ok, c.want)
		}
	}
}

func TestWordsAreOnTheOwnersClock(t *testing.T) {
	now := time.Date(2026, 12, 24, 1, 14, 0, 0, time.UTC)
	s := State{Provider: "Claude", Kind: "session limit", Since: now, Until: now.Add(26 * time.Minute), Timed: true}
	if got, want := s.Words(now), "Claude: the session limit is reached, goes on at 02:40 CET"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	s.Until, s.Timed = now.Add(72*time.Hour), false
	if got, want := s.Words(now), "Claude: the session limit is reached, tries again at Dec 27 02:14 CET"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestAReportsLimitIsBounded(t *testing.T) {
	if l := FromReport([]byte(`{"limit":{"kind":"<script>","text":"x"}}`)); l == nil || l.Kind != "usage limit" {
		t.Fatalf("%+v", l)
	}
	if FromReport([]byte(`{"stop_reason":"end_turn"}`)) != nil || FromReport(nil) != nil {
		t.Fatal("no limit was named")
	}
}
