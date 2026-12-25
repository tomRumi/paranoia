package ops

import (
	"context"
	"fmt"
	"log"
	"time"
)

// Signal is one key's state as a cause sees it now: Firing with the words for it, or clear. A key a cause cannot judge this round (it could not read what it judges by, or the
// reading is inside a hysteresis band) is left out of its answer: the alert stays as it is, neither raised nor resolved on a guess.
type Signal struct {
	Key    string
	Firing bool
	Text   string
}

// Cause is one checker: its name (the alert's cause) and the check, which returns every key it could judge. A check may return signals and an error together (some keys judged,
// some not).
type Cause struct {
	Name  string
	Check func(ctx context.Context) ([]Signal, error)
}

// CauseDeputyRuns is a cause with a phone switch and no checker here: pkg/deputy/runs raises and resolves its keys itself.
const CauseDeputyRuns = "deputy_runs"

// The Watch's two rules against noise and blindness:
//   - ClearRounds: a key resolves only after this many clear rounds in a row, so a flapping condition is one episode, not one per flap;
//   - FailRounds: a cause that cannot check this many rounds in a row raises ops.check:<cause>, so a blind check is itself an alert, not silence.
const (
	ClearRounds = 3
	FailRounds  = 3
)

// Watch runs the causes on one interval and raises or resolves their keys.
type Watch struct {
	Alerts Alerts
	Causes []Cause
	Every  time.Duration // default 30 s
	Log    *log.Logger   // default log.Default()

	clear map[string]int // key -> clear rounds in a row
	fails map[string]int // cause -> failed rounds in a row
}

// Run checks once at once, then every Every, until ctx ends.
func (w *Watch) Run(ctx context.Context) {
	if w.Every <= 0 {
		w.Every = 30 * time.Second
	}
	t := time.NewTicker(w.Every)
	defer t.Stop()
	for {
		w.Once(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Once runs every cause one time.
func (w *Watch) Once(ctx context.Context) {
	if w.clear == nil {
		w.clear, w.fails = map[string]int{}, map[string]int{}
	}
	lg := w.Log
	if lg == nil {
		lg = log.Default()
	}
	for _, c := range w.Causes {
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		sigs, err := c.Check(cctx)
		cancel()
		blind := Signal{Key: "ops.check:" + c.Name}
		if err != nil {
			w.fails[c.Name]++
			if w.fails[c.Name] == 1 {
				lg.Printf("ops: the %s check cannot run: %v", c.Name, err)
			}
			if n := w.fails[c.Name]; n >= FailRounds {
				blind.Firing = true
				blind.Text = fmt.Sprintf("The %s check has not been able to run for %d rounds, so its problems are neither raised nor cleared: %s", c.Name, n, clip(err.Error(), 300))
			}
		} else {
			w.fails[c.Name] = 0
		}
		if err == nil || blind.Firing {
			sigs = append(sigs, blind)
		}
		for _, s := range sigs {
			if err := w.apply(ctx, c.Name, s); err != nil && ctx.Err() == nil {
				lg.Printf("ops: alert %s: %v", s.Key, err)
			}
		}
	}
}

func (w *Watch) apply(ctx context.Context, cause string, s Signal) error {
	if s.Firing {
		w.clear[s.Key] = 0
		return w.Alerts.Raise(ctx, 0, s.Key, s.Text, cause)
	}
	w.clear[s.Key]++
	if w.clear[s.Key] < ClearRounds {
		return nil
	}
	return w.Alerts.Resolve(ctx, s.Key)
}
