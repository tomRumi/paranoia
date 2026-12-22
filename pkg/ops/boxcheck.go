package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"
)

// BoxCheckStatusPath is where the box check (ops/box-check.sh, root, paranoia-boxcheck.timer: at boot and hourly) writes its outcome, unless AO_BOXCHECK_STATUS says otherwise.
const BoxCheckStatusPath = "/var/lib/paranoia/boxcheck/ao.json"

// BoxCheckLate is how old the last outcome may be before the check itself counts as stopped: three missed hourly runs.
const BoxCheckLate = 3 * time.Hour

// BoxCheck is how the app sees the box check: its outcome file ({at: RFC3339 UTC, ok, checks: [{name, ok, detail}]}) and when this process started (a missing file counts
// against the check only once this process has run for BoxCheckLate itself).
type BoxCheck struct {
	Path    string
	Started time.Time
	Now     func() time.Time                  // default time.Now
	Read    func(path string) ([]byte, error) // default os.ReadFile
}

// Cause raises box.check while the last outcome has red checks, naming each with its detail, and box.late while the last outcome is older than BoxCheckLate (or there is
// none and this process is that old). A file that does not parse, or has no time, is a check error: the Watch raises ops.check:box by itself after FailRounds.
func (b BoxCheck) Cause() Cause {
	return Cause{Name: "box", Check: func(context.Context) ([]Signal, error) {
		now, read := b.Now, b.Read
		if now == nil {
			now = time.Now
		}
		if read == nil {
			read = os.ReadFile
		}
		raw, err := read(b.Path)
		if errors.Is(err, fs.ErrNotExist) {
			late := Signal{Key: "box.late", Firing: now().Sub(b.Started) > BoxCheckLate}
			if late.Firing {
				late.Text = "The box check has not run for 3 h: its outcome " + b.Path + " does not exist."
			}
			return []Signal{{Key: "box.check"}, late}, nil
		}
		if err != nil {
			return nil, err
		}
		var st struct {
			At     string `json:"at"`
			OK     bool   `json:"ok"`
			Checks []struct {
				Name   string `json:"name"`
				OK     bool   `json:"ok"`
				Detail string `json:"detail"`
			} `json:"checks"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			return nil, fmt.Errorf("the box check outcome %s does not parse: %w", b.Path, err)
		}
		at, err := time.Parse(time.RFC3339, st.At)
		if err != nil {
			return nil, fmt.Errorf("the box check outcome %s has no valid time: %w", b.Path, err)
		}
		var red []string
		for _, c := range st.Checks {
			if !c.OK {
				red = append(red, clip(c.Name, 40)+": "+strings.TrimRight(clip(c.Detail, 300), "; "))
			}
		}
		check := Signal{Key: "box.check", Firing: !st.OK || len(red) > 0}
		if check.Firing {
			check.Text = clip("The box check is red: "+strings.Join(red, "; "), 1200)
		}
		late := Signal{Key: "box.late", Firing: now().Sub(at) > BoxCheckLate}
		if late.Firing {
			late.Text = "The box check has not run for " + dur(now().Sub(at).Seconds()) + "."
		}
		return []Signal{check, late}, nil
	}}
}
