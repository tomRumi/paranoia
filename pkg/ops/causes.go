package ops

import (
	"agent_orchestrator/pkg/cut"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
)

// The causes of v1 (design 13.3, the part this branch owns). Each resolves by itself when its condition clears. Not here: the egress refusal spike (v1.1, decision D7).

// Thresholds of the engine causes: the loop's last tick (design 13.3: older than 60 s fires), and how late a card may be for the engine to act on it.
const (
	LoopStale   = 60 * time.Second
	OverdueLate = 5 * time.Minute
)

// StallText is the one phrase for a stalled engine loop, used by this cause and by the watchdog script (ops/watchdog/ao-watchdog writes the same words; TestWatchdogScript holds
// them equal), so the phone and the status page say the same thing.
func StallText(ageSec float64) string {
	return fmt.Sprintf("The engine loop is stalled: its last tick was %s ago. The app answers; cards do not move.", dur(ageSec))
}

// EngineCause reads the engine's own health (the figures /healthz serves): a loop that has not ticked for LoopStale while the process is alive (a stalled loop), and a card the engine
// should have acted on more than OverdueLate ago.
func EngineCause(health func(ctx context.Context) contract.Health) Cause {
	return Cause{Name: "engine", Check: func(ctx context.Context) ([]Signal, error) {
		h := health(ctx)
		loop := Signal{Key: "engine.loop", Firing: h.LoopAgeSeconds > LoopStale.Seconds()}
		if loop.Firing {
			loop.Text = StallText(h.LoopAgeSeconds)
			if h.LastError != "" {
				loop.Text += " Last error: " + clip(h.LastError, 200)
			}
		}
		sigs := []Signal{loop}
		if strings.HasPrefix(h.LastError, "health:") { // the overdue figure itself could not be read: no verdict on it
			return sigs, nil
		}
		over := Signal{Key: "engine.overdue", Firing: h.MaxOverdueSecs > OverdueLate.Seconds()}
		if over.Firing {
			over.Text = fmt.Sprintf("A card is overdue by %s: the engine should have acted on it and has not (%d active, %d blocked).", dur(h.MaxOverdueSecs), h.Active, h.Blocked)
		}
		return append(sigs, over), nil
	}}
}

// Probes are the host checks readiness runs before every start (pkg/ready), asked here on their own so a broken host is an alert before a card runs into it.
// A nil probe is not asked. Disk returns the percentage used and the percentage at which new runs are refused.
type Probes struct {
	Disk   func(ctx context.Context) (used, stop int, err error)
	Vault  func(ctx context.Context) error
	Squid  func(ctx context.Context) error
	Memory func(ctx context.Context) error
	Broker func(ctx context.Context) error
}

// DiskWarn is how many points below the stop level the disk alert fires (early enough to act before runs are refused), DiskClear how many below it the disk must fall for the
// alert to clear: between the two the reading is no verdict, so a disk hovering at the line is one episode.
const (
	DiskWarn  = 10
	DiskClear = 15
)

// ReadinessCause turns each probe into a key ready.<name>.
func ReadinessCause(p Probes) Cause {
	return Cause{Name: "readiness", Check: func(ctx context.Context) ([]Signal, error) {
		var sigs []Signal
		var errs []error
		if p.Disk != nil {
			used, stop, err := p.Disk(ctx)
			if err != nil {
				errs = append(errs, fmt.Errorf("disk: %w", err))
			} else {
				switch {
				case used >= stop-DiskWarn:
					sigs = append(sigs, Signal{Key: "ready.disk", Firing: true, Text: fmt.Sprintf("The disk is %d%% full. New runs are refused at %d%%.", used, stop)})
				case used <= stop-DiskClear:
					sigs = append(sigs, Signal{Key: "ready.disk"})
				}
			}
		}
		for _, x := range []struct {
			key, what string
			fn        func(context.Context) error
		}{
			{"ready.vault", "The vault (OpenBao) is sealed or does not answer: no run can get its secrets.", p.Vault},
			{"ready.squid", "The egress proxy is down: no run can reach the outside.", p.Squid},
			{"ready.memory", "The memory service does not answer: runs that need memory are refused.", p.Memory},
			{"ready.broker", "The broker does not answer: no run can start, and phone alerts cannot be sent.", p.Broker},
		} {
			if x.fn == nil {
				continue
			}
			s := Signal{Key: x.key}
			if err := x.fn(ctx); err != nil {
				s.Firing, s.Text = true, x.what+" ("+clip(err.Error(), 160)+")"
			}
			sigs = append(sigs, s)
		}
		return sigs, errors.Join(errs...)
	}}
}

// CIStale is how long a CI run of a base branch may stay unfinished before it is an alert (3 h: push-only CI, a gate takes up to 2.5 h), when the owner has not set ci_stale_hours.
const CIStale = 3 * time.Hour

// WatchdogStale is how old the watchdog's heartbeat may be. Its timer (ops/units/ao-watchdog.timer) first runs 1 min after boot and then every minute, so four minutes is a first
// run plus two missed ones (TestWatchdogTimerFitsTheStaleLimit holds the timer to it).
const WatchdogStale = 4 * time.Minute

// Watchdog is how the app sees its watchdog (ops/watchdog/ao-watchdog): the heartbeat file the script writes at the end of each run ("<unix seconds> <result>": ok, problem
// sent: <title>, problem already sent, or NOT SENT: <why>), and when this process started: a heartbeat from before the start (a reboot, a restart) is waited for, up to
// WatchdogStale after the start, not judged.
type Watchdog struct {
	Heartbeat string // AO_WATCHDOG_HEARTBEAT; "": not configured on this instance, which is itself an alert
	Started   time.Time
}

// WatchdogReading is the watchdog's state in words: OK (it ran within WatchdogStale and its last run could send), Waiting (not seen since the app started, within the grace), or
// Firing (anything else: not configured, never run, stale, unreadable, or its last run could not send).
type WatchdogReading struct {
	OK, Waiting, Firing bool
	Words               string
}

// Read reads the heartbeat.
func (w Watchdog) Read() WatchdogReading {
	if w.Heartbeat == "" {
		return WatchdogReading{Firing: true, Words: "the watchdog is not configured on this instance (AO_WATCHDOG_HEARTBEAT is not set in app.env)"}
	}
	grace := time.Since(w.Started) < WatchdogStale
	b, err := os.ReadFile(w.Heartbeat)
	if errors.Is(err, fs.ErrNotExist) {
		if grace {
			return WatchdogReading{Waiting: true, Words: "the watchdog has not run yet since the app started"}
		}
		return WatchdogReading{Firing: true, Words: "the watchdog has never run (no heartbeat at " + w.Heartbeat + ")"}
	}
	if err != nil {
		return WatchdogReading{Firing: true, Words: "the watchdog's heartbeat cannot be read: " + clip(err.Error(), 160)}
	}
	sec, result, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	n, err := strconv.ParseInt(sec, 10, 64)
	if err != nil || result == "" {
		return WatchdogReading{Firing: true, Words: "the watchdog's heartbeat cannot be read (" + w.Heartbeat + " holds no time and result)"}
	}
	at := time.Unix(n, 0)
	ran := "the watchdog last ran " + dur(time.Since(at).Seconds()) + " ago"
	switch {
	case at.Before(w.Started) && grace:
		return WatchdogReading{Waiting: true, Words: ran + ", before the app started; waiting for its next run"}
	case time.Since(at) > WatchdogStale:
		return WatchdogReading{Firing: true, Words: ran}
	case strings.HasPrefix(result, "NOT SENT"):
		return WatchdogReading{Firing: true, Words: ran + " and could not send: " + clip(result, 200)}
	}
	return WatchdogReading{OK: true, Words: ran + ": " + clip(result, 200)}
}

// Cause raises watchdog.stale when the watchdog is not doing its job (Read Firing): then a dead app would reach no one. While it is waited for, the key is not judged.
func (w Watchdog) Cause() Cause {
	return Cause{Name: "watchdog", Check: func(context.Context) ([]Signal, error) {
		r := w.Read()
		if r.Waiting {
			return nil, nil
		}
		s := Signal{Key: "watchdog.stale", Firing: r.Firing}
		if r.Firing {
			s.Text = "The watchdog is not doing its job: " + r.Words + ". If the app dies, nothing reaches the phone (ao-watchdog.timer, a user timer of ao_app)."
		}
		return []Signal{s}, nil
	}}
}

// CardSlowFactor is how many times a stage's median stay a card may stay in it before it is slow, when the owner has not set card_slow_factor; CardSlowSamples is how many finished
// stays a stage needs before its median is a judge (fewer: no verdict on that stage).
const (
	CardSlowFactor  = 3.0
	CardSlowSamples = 5
)

// Stay is one stay of a card in a stage, as card_slow judges it: Open is the stay the card is in now, Seconds how long it has lasted (so far).
type Stay struct {
	Card, Project, Stage string
	Seconds              float64
	Open                 bool
}

// SlowCards are the open stays that last more than factor times the median of the finished stays of the same stage in the same project, judged from CardSlowSamples finished
// stays on; the slowest first.
func SlowCards(stays []Stay, factor float64) (slow []Stay, median map[string]float64) {
	done := map[string][]float64{}
	for _, s := range stays {
		if !s.Open {
			done[s.Project+"\x00"+s.Stage] = append(done[s.Project+"\x00"+s.Stage], s.Seconds)
		}
	}
	median = map[string]float64{}
	for k, v := range done {
		if len(v) >= CardSlowSamples {
			sort.Float64s(v)
			m := v[len(v)/2]
			if len(v)%2 == 0 {
				m = (v[len(v)/2-1] + v[len(v)/2]) / 2
			}
			median[k] = m
		}
	}
	for _, s := range stays {
		if m, ok := median[s.Project+"\x00"+s.Stage]; s.Open && ok && s.Seconds > factor*m {
			slow = append(slow, s)
		}
	}
	sort.Slice(slow, func(i, j int) bool { return slow[i].Seconds > slow[j].Seconds })
	return slow, median
}

// CardSlowCause raises card_slow while a card that is not Done or Blocked stays in its stage more than factor (nil: CardSlowFactor) times that stage's median stay in its project
// (SlowCards). read gives every stay of the open cards and the finished stays of the others.
func CardSlowCause(read func(ctx context.Context) ([]Stay, error), factor func(ctx context.Context) float64) Cause {
	return Cause{Name: "card_slow", Check: func(ctx context.Context) ([]Signal, error) {
		f := CardSlowFactor
		if factor != nil {
			f = factor(ctx)
		}
		stays, err := read(ctx)
		if err != nil {
			return nil, err
		}
		slow, median := SlowCards(stays, f)
		s := Signal{Key: "card_slow", Firing: len(slow) > 0}
		if s.Firing {
			var parts []string
			for i, c := range slow {
				if i == 5 {
					parts = append(parts, fmt.Sprintf("and %d more", len(slow)-5))
					break
				}
				parts = append(parts, fmt.Sprintf("%s in %s for %s (median %s)", c.Card, c.Stage, dur(c.Seconds), dur(median[c.Project+"\x00"+c.Stage])))
			}
			s.Text = fmt.Sprintf("%d card(s) stay far longer than usual in their stage: %s. Slow means more than %g times the median of the stage's finished stays in its project.",
				len(slow), strings.Join(parts, "; "), f)
		}
		return []Signal{s}, nil
	}}
}

func dur(sec float64) string {
	d := time.Duration(sec) * time.Second
	if d >= time.Hour {
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
	if d >= 2*time.Minute {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return fmt.Sprintf("%d s", int(sec))
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return cut.At(s, n) + "…"
}
