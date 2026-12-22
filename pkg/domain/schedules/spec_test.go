package schedules

import (
	"strings"
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestParseSpecAcceptsTheThreeFormsAndNamesThemCanonically(t *testing.T) {
	for in, want := range map[string]string{
		"every 6 hours":              "every 6 hours",
		"  Every 1 HOUR ":            "every 1 hour",
		"daily at 6:30":              "daily at 06:30",
		"Daily at 06:30":             "daily at 06:30",
		"weekly on Mon at 23:05":     "weekly on monday at 23:05",
		"weekly on sunday at 0:00":   "weekly on sunday at 00:00",
		"every 168 hours":            "every 168 hours",
		"weekly  on  friday  at 8:5": "",
	} {
		s, err := ParseSpec(in)
		if want == "" {
			if err == nil {
				t.Errorf("%q: accepted, got %q", in, s)
			}
			continue
		}
		if err != nil || s.String() != want {
			t.Errorf("%q: got %q, %v; want %q", in, s, err, want)
		}
	}
}

func TestParseSpecRefusesWhatIsNotOneOfThemInWordsThatListThem(t *testing.T) {
	for _, in := range []string{"", "hourly", "every 0 hours", "every 169 hours", "every 30 minutes", "every x hours", "daily at 24:00", "daily at 12:60", "daily", "weekly on funday at 10:00", "weekly at 10:00", "0 6 * * *", "daily at 06:30 and daily at 07:00"} {
		_, err := ParseSpec(in)
		if err == nil {
			t.Errorf("%q: accepted", in)
			continue
		}
		for _, form := range []string{"every N hours", "daily at HH:MM", "weekly on"} {
			if !strings.Contains(err.Error(), form) {
				t.Errorf("%q: the refusal %q does not show the form %q", in, err, form)
			}
		}
	}
}

func TestNextIsTheFirstTimeStrictlyAfter(t *testing.T) {
	for _, c := range []struct{ spec, after, want string }{
		{"every 6 hours", "2026-12-12 18:00", "2026-12-13 00:00"},
		{"every 1 hour", "2026-12-12 18:00", "2026-12-12 19:00"},
		{"daily at 06:30", "2026-12-12 06:29", "2026-12-12 06:30"},
		{"daily at 06:30", "2026-12-12 06:30", "2026-12-13 06:30"}, // strictly after: a firing at its own minute is not due again
		{"daily at 06:30", "2026-12-12 23:59", "2026-12-13 06:30"},
		{"daily at 00:00", "2026-12-31 12:00", "2027-01-01 00:00"},
		{"weekly on monday at 07:00", "2026-12-12 10:00", "2026-12-14 07:00"}, // 2026-12-12 is a Saturday
		{"weekly on saturday at 07:00", "2026-12-12 10:00", "2026-12-19 07:00"},
		{"weekly on saturday at 11:00", "2026-12-12 10:00", "2026-12-12 11:00"},
		{"weekly on sunday at 07:00", "2026-12-12 10:00", "2026-12-13 07:00"},
	} {
		s, err := ParseSpec(c.spec)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Next(at(c.after)); !got.Equal(at(c.want)) {
			t.Errorf("%s after %s: got %s, want %s", c.spec, c.after, got.Format("2006-01-02 15:04"), c.want)
		}
	}
}

// A window missed (the app was down for days) is one firing, not one per window: the next run is computed from now, never from the missed time.
func TestAMissedWindowGivesOneNextRunFromNow(t *testing.T) {
	for _, spec := range []string{"every 6 hours", "daily at 06:30", "weekly on monday at 07:00"} {
		s, _ := ParseSpec(spec)
		missed := at("2026-12-01 06:30")
		now := at("2026-12-12 18:00")
		n := s.Next(now)
		if !n.After(now) || n.Sub(now) > 7*24*time.Hour {
			t.Errorf("%s: next %s is not within a period after now", spec, n)
		}
		if s.Next(missed).After(now) {
			t.Errorf("%s: the sanity case is wrong", spec)
		}
	}
}

func TestNextIsUTCWhateverTheLocationOfTheInput(t *testing.T) {
	s, _ := ParseSpec("daily at 06:30")
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip("no tzdata")
	}
	got := s.Next(time.Date(2026, 12, 12, 5, 0, 0, 0, berlin)) // 04:00 UTC
	if !got.Equal(at("2026-12-12 06:30")) || got.Location() != time.UTC {
		t.Errorf("got %s", got)
	}
}

func TestOwnerClockShowsCETWithItsZoneName(t *testing.T) {
	if got := OwnerClock(at("2026-12-12 06:30")); got != "2026-12-12 07:30 CET" {
		t.Errorf("winter: %q", got)
	}
	if got := OwnerClock(at("2026-07-12 06:30")); got != "2026-07-12 08:30 CEST" {
		t.Errorf("summer: %q", got)
	}
}

func TestCheckHoldsTheFieldsToTheirRules(t *testing.T) {
	ok := Input{Name: "Weekly updates", Prompt: "Check for updates.", Spec: "weekly on monday at 07:00"}
	if _, err := ok.Check(); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]Input{
		"no name":      {Prompt: "x", Spec: "daily at 06:00"},
		"blank name":   {Name: "  ", Prompt: "x", Spec: "daily at 06:00"},
		"long name":    {Name: strings.Repeat("n", 81), Prompt: "x", Spec: "daily at 06:00"},
		"no prompt":    {Name: "n", Spec: "daily at 06:00"},
		"long prompt":  {Name: "n", Prompt: strings.Repeat("p", MaxPrompt+1), Spec: "daily at 06:00"},
		"bad schedule": {Name: "n", Prompt: "x", Spec: "sometimes"},
	} {
		if _, err := in.Check(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
