package ops

import (
	"io/fs"
	"strings"
	"testing"
	"time"
)

func boxCause(file *string, now *time.Time, started time.Time) Cause {
	return BoxCheck{Path: "/x/ao.json", Started: started, Now: func() time.Time { return *now },
		Read: func(string) ([]byte, error) {
			if *file == "" {
				return nil, fs.ErrNotExist
			}
			return []byte(*file), nil
		}}.Cause()
}

func boxFile(at time.Time, ok bool, checks string) string {
	o := "true"
	if !ok {
		o = "false"
	}
	return `{"at":"` + at.Format(time.RFC3339) + `","ok":` + o + `,"checks":[` + checks + `]}`
}

// The box check's red checks reach the owner in their own words, a stale or missing outcome is an alert of its own, and a green outcome clears both.
func TestBoxCheckCause(t *testing.T) {
	now := t0
	file := boxFile(t0.Add(-10*time.Minute), true, `{"name":"tailscale","ok":true,"detail":"running"}`)
	c := boxCause(&file, &now, t0.Add(-10*time.Hour))
	if m := sig(t, c); m["box.check"].Firing || m["box.late"].Firing || len(m) != 2 {
		t.Fatalf("a green box check fires: %+v", m)
	}
	file = boxFile(t0.Add(-10*time.Minute), false, `{"name":"tailscale","ok":true,"detail":"running"},{"name":"exposure","ok":false,"detail":"open to the internet: 8080/tcp from Anywhere; "},{"name":"reboot","ok":false,"detail":"A reboot is pending"}`)
	m := sig(t, c)
	if !m["box.check"].Firing || m["box.check"].Text != "The box check is red: exposure: open to the internet: 8080/tcp from Anywhere; reboot: A reboot is pending" {
		t.Errorf("red checks: %+v", m)
	}
	now = t0.Add(3 * time.Hour) // the last outcome is 3 h 10 min old: the hourly check stopped
	if m := sig(t, c); !m["box.late"].Firing || !strings.Contains(m["box.late"].Text, "The box check has not run for") {
		t.Errorf("a stale box check is not late: %+v", m)
	}
}

func TestBoxCheckCauseWithoutAFile(t *testing.T) {
	now, file := t0, ""
	c := boxCause(&file, &now, t0.Add(-1*time.Hour))
	if m := sig(t, c); m["box.late"].Firing || m["box.check"].Firing {
		t.Errorf("a young process with no file fires: %+v", m)
	}
	now = t0.Add(2*time.Hour + time.Minute) // the process has run 3 h 1 min with no outcome
	if m := sig(t, c); !m["box.late"].Firing {
		t.Errorf("no outcome after 3 h is not late: %+v", m)
	}
	file = "{"
	if _, err := c.Check(nil); err == nil {
		t.Error("an outcome that does not parse was no check error")
	}
}
