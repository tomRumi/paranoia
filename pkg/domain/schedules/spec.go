// Package schedules is the pure part of the deputy-owner's scheduled tasks: the schedule text and its next run, the rules a name and a prompt are held to, and the ports the store
// implements. The service (pkg/service/schedules) applies them and writes the history; the loop that fires them is pkg/schedule.
//
// Paranoia has no cron parser vendored, and what the owner needs is three forms, so those three are the whole syntax. All times are UTC (the one clock of the box); the page shows the
// owner's clock next to it (OwnerClock).
package schedules

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the owner's clock is looked up by name; the box needs no zoneinfo for it
)

// Forms is what a schedule may say, in words, for every refusal and for the pages.
const Forms = "every N hours (N from 1 to 168), daily at HH:MM, or weekly on <day> at HH:MM (UTC)"

// MaxHours is the longest "every N hours": a week. A longer period is a weekly schedule.
const MaxHours = 168

type kind int

const (
	everyKind kind = iota + 1
	dailyKind
	weeklyKind
)

// Spec is a parsed schedule.
type Spec struct {
	kind     kind
	hours    int
	hour, mn int
	day      time.Weekday
}

var (
	everyRe = regexp.MustCompile(`^every (\d{1,3}) hours?$`)
	dailyRe = regexp.MustCompile(`^daily at (\d{1,2}):(\d{2})$`)
	weekRe  = regexp.MustCompile(`^weekly on ([a-z]+) at (\d{1,2}):(\d{2})$`)
)

var days = []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}

func dayOf(w string) (time.Weekday, bool) {
	for i, d := range days {
		if w == d || (len(w) == 3 && strings.HasPrefix(d, w)) {
			return time.Weekday(i), true
		}
	}
	return 0, false
}

func clock(h, m string) (int, int, bool) {
	hh, _ := strconv.Atoi(h)
	mm, _ := strconv.Atoi(m)
	return hh, mm, hh < 24 && mm < 60
}

// ParseSpec reads the text of a schedule: one of the forms in Forms, in any case and spacing. A text that is none of them is refused in words that list them.
func ParseSpec(text string) (Spec, error) {
	t := strings.ToLower(strings.Join(strings.Fields(text), " "))
	if m := everyRe.FindStringSubmatch(t); m != nil {
		n, _ := strconv.Atoi(m[1])
		if n >= 1 && n <= MaxHours {
			return Spec{kind: everyKind, hours: n}, nil
		}
	} else if m := dailyRe.FindStringSubmatch(t); m != nil {
		if h, mn, ok := clock(m[1], m[2]); ok {
			return Spec{kind: dailyKind, hour: h, mn: mn}, nil
		}
	} else if m := weekRe.FindStringSubmatch(t); m != nil {
		d, isDay := dayOf(m[1])
		if h, mn, ok := clock(m[2], m[3]); ok && isDay {
			return Spec{kind: weeklyKind, day: d, hour: h, mn: mn}, nil
		}
	}
	return Spec{}, fmt.Errorf("%q is not a schedule: write %s", strings.TrimSpace(text), Forms)
}

// String is the canonical text of the schedule, the one that is stored and shown.
func (s Spec) String() string {
	switch s.kind {
	case everyKind:
		if s.hours == 1 {
			return "every 1 hour"
		}
		return fmt.Sprintf("every %d hours", s.hours)
	case dailyKind:
		return fmt.Sprintf("daily at %02d:%02d", s.hour, s.mn)
	case weeklyKind:
		return fmt.Sprintf("weekly on %s at %02d:%02d", days[s.day], s.hour, s.mn)
	}
	return ""
}

// Next is the first run strictly after the given time, in UTC. It is always computed from the moment given (now), never from a run that was missed, so a window missed while the app
// was down is one run at the next time, not one run per window.
func (s Spec) Next(after time.Time) time.Time {
	after = after.UTC()
	switch s.kind {
	case everyKind:
		return after.Truncate(time.Minute).Add(time.Duration(s.hours) * time.Hour)
	case dailyKind:
		c := time.Date(after.Year(), after.Month(), after.Day(), s.hour, s.mn, 0, 0, time.UTC)
		if !c.After(after) {
			c = c.AddDate(0, 0, 1)
		}
		return c
	case weeklyKind:
		c := time.Date(after.Year(), after.Month(), after.Day(), s.hour, s.mn, 0, 0, time.UTC)
		c = c.AddDate(0, 0, (int(s.day)-int(c.Weekday())+7)%7)
		if !c.After(after) {
			c = c.AddDate(0, 0, 7)
		}
		return c
	}
	return time.Time{}
}

// OwnerClock is a time on the owner's clock (CET, and CEST in summer, as its own zone names it), for the page next to the UTC time.
func OwnerClock(t time.Time) string {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		return ""
	}
	return t.In(loc).Format("2006-01-02 15:04 MST")
}
