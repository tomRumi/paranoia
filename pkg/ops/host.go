package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// The host causes: what the box itself reports, so a failing backup, a starved host or a dead unit is an alert before anyone looks. Each takes its readers as
// fields (the file, /proc, systemctl, the clock), so a test gives it text and a time and touches no real host. The cause names are phone switches (settings.AlertCauses).

// Thresholds of the host causes. A backup is late after BackupLate (the nightly run plus two hours of slack); memory fires when MemAvailable falls below MemWarn percent of
// MemTotal and clears at MemClear (between the two the reading is no verdict, as for DiskWarn and DiskClear); a kernel out-of-memory kill that is not a container's own limit stays an alert for OOMHold.
const (
	BackupLate = 26 * time.Hour
	MemWarn    = 10
	MemClear   = 15
	OOMHold    = time.Hour
)

// BackupStatusPath is where the nightly backup (ops/nightly-backup.sh, root) writes its outcome, unless AO_BACKUP_STATUS says otherwise.
const BackupStatusPath = "/var/lib/paranoia/backup/ao.json"

// Backup is how the app sees the nightly backup: its status file ({at: RFC3339 UTC, ok, step, error, snapshot, offsite, held, accept}), and when this process started (a file that
// is missing counts against the backup only once this process has run for BackupLate itself).
type Backup struct {
	Path    string
	Started time.Time
	Now     func() time.Time                  // default time.Now
	Read    func(path string) ([]byte, error) // default os.ReadFile
}

// Cause raises backup.failed while the last run reports ok false, backup.held while a restored install waits for the owner's acceptance (ops/restore.sh), and backup.late while the last run is older than BackupLate (or there is no file and this process is that old).
// A file that does not parse, or has no time, is a check error: the Watch raises ops.check:backup by itself after FailRounds.
func (b Backup) Cause() Cause {
	return Cause{Name: "backup", Check: func(context.Context) ([]Signal, error) {
		now, read := b.Now, b.Read
		if now == nil {
			now = time.Now
		}
		if read == nil {
			read = os.ReadFile
		}
		raw, err := read(b.Path)
		if errors.Is(err, fs.ErrNotExist) {
			late := Signal{Key: "backup.late", Firing: now().Sub(b.Started) > BackupLate}
			if late.Firing {
				late.Text = "No nightly backup has finished in 26 h: the status file " + b.Path + " does not exist."
			}
			return []Signal{{Key: "backup.failed"}, {Key: "backup.held"}, late}, nil
		}
		if err != nil {
			return nil, err
		}
		var st struct {
			At     string `json:"at"`
			OK     bool   `json:"ok"`
			Step   string `json:"step"`
			Error  string `json:"error"`
			Held   bool   `json:"held"`
			Accept string `json:"accept"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			return nil, fmt.Errorf("the backup status %s does not parse: %w", b.Path, err)
		}
		at, err := time.Parse(time.RFC3339, st.At)
		if err != nil {
			return nil, fmt.Errorf("the backup status %s has no valid time: %w", b.Path, err)
		}
		failed := Signal{Key: "backup.failed", Firing: !st.OK}
		if failed.Firing {
			failed.Text = fmt.Sprintf("The nightly backup failed at step %s: %s", clip(st.Step, 80), clip(st.Error, 300))
		}
		held := Signal{Key: "backup.held", Firing: st.Held}
		if held.Firing {
			held.Text = "This install was restored from a backup and waits for your acceptance: until then nothing is saved off this server. Accept with: " + clip(st.Accept, 200)
		}
		late := Signal{Key: "backup.late", Firing: now().Sub(at) > BackupLate}
		if late.Firing {
			late.Text = "No nightly backup has finished in 26 h: the last one ran " + dur(now().Sub(at).Seconds()) + " ago."
		}
		return []Signal{failed, held, late}, nil
	}}
}

// HostMemory reads /proc/meminfo, /proc/vmstat and the journal through its fields (tests give them text).
type HostMemory struct {
	Meminfo func() ([]byte, error)                                   // default: /proc/meminfo
	Vmstat  func() ([]byte, error)                                   // default: /proc/vmstat
	Journal func(ctx context.Context, args []string) ([]byte, error) // default: journalctl
	Now     func() time.Time                                         // default time.Now
}

// Cause raises host.memory while MemAvailable is below MemWarn percent of MemTotal (cleared from MemClear on), and host.oom for OOMHold after the kernel's oom_kill counter grew
// by a kill that is not a container's own limit (oom.go).
// The first reading of the counter is only the baseline: kills from before the app started are not news. A reading that cannot be had is a check error.
func (h HostMemory) Cause() Cause {
	var seen bool
	var last int64
	var grew time.Time
	var text string
	var klog oomLog
	return Cause{Name: "host_memory", Check: func(ctx context.Context) ([]Signal, error) {
		now := h.Now
		if now == nil {
			now = time.Now
		}
		var sigs []Signal
		var errs []error
		total, avail, err := h.memory()
		if err != nil {
			errs = append(errs, err)
		} else {
			pct := float64(avail) * 100 / float64(total)
			switch {
			case pct < MemWarn:
				sigs = append(sigs, Signal{Key: "host.memory", Firing: true, Text: fmt.Sprintf("The host is short of memory: %d MB of %d MB available (%.0f%%). Runs and services may be killed.", avail/1024, total/1024, pct)})
			case pct >= MemClear:
				sigs = append(sigs, Signal{Key: "host.memory"})
			}
		}
		n, err := h.oomKills()
		if err != nil {
			errs = append(errs, err)
		} else {
			if seen && n > last {
				kills, why := klog.judge(ctx, h, n-last)
				if len(kills) > 0 || why != "" {
					grew = now()
					// Kept until the next such kill: a container's kill does not reword the alert.
					text = "The kernel killed a process for lack of memory"
					if len(kills) > 0 {
						text += ": " + strings.Join(kills, "; ")
					}
					text += fmt.Sprintf(" (%d since boot)", n)
					if why != "" {
						text += "; " + why
					}
					text += "; see journalctl -k -g oom"
				}
			} else if klog.cursor == "" {
				klog.mark(ctx, h) // not in the round that lost the place: a late line must not explain a later kill
			}
			if seen {
				s := Signal{Key: "host.oom", Firing: !grew.IsZero() && now().Sub(grew) < OOMHold}
				if s.Firing {
					s.Text = text
				}
				sigs = append(sigs, s)
			}
			seen, last = true, n
		}
		return sigs, errors.Join(errs...)
	}}
}

func (h HostMemory) memory() (total, avail int64, err error) {
	read := h.Meminfo
	if read == nil {
		read = func() ([]byte, error) { return os.ReadFile("/proc/meminfo") }
	}
	raw, err := read()
	if err != nil {
		return 0, 0, err
	}
	for _, l := range strings.Split(string(raw), "\n") {
		k, v, _ := strings.Cut(l, ":")
		f := strings.Fields(v)
		if len(f) == 0 || (k != "MemTotal" && k != "MemAvailable") {
			continue
		}
		n, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			return 0, 0, fmt.Errorf("meminfo %s: %w", k, err)
		}
		if k == "MemTotal" {
			total = n
		} else {
			avail = n
		}
	}
	if total <= 0 || avail <= 0 {
		return 0, 0, errors.New("meminfo has no MemTotal and MemAvailable")
	}
	return total, avail, nil
}

func (h HostMemory) oomKills() (int64, error) {
	read := h.Vmstat
	if read == nil {
		read = func() ([]byte, error) { return os.ReadFile("/proc/vmstat") }
	}
	raw, err := read()
	if err != nil {
		return 0, err
	}
	for _, l := range strings.Split(string(raw), "\n") {
		if k, v, ok := strings.Cut(l, " "); ok && k == "oom_kill" {
			return strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		}
	}
	return 0, errors.New("vmstat has no oom_kill counter")
}

// FailedUnits asks the system manager for its failed units. Run is the command's output (default: systemctl list-units --state=failed --plain --no-legend).
type FailedUnits struct {
	Run func(ctx context.Context) ([]byte, error)
}

// Cause raises host.units while any unit is failed, naming up to ten of them, and clears when none is.
func (f FailedUnits) Cause() Cause {
	return Cause{Name: "host_units", Check: func(ctx context.Context) ([]Signal, error) {
		run := f.Run
		if run == nil {
			run = func(ctx context.Context) ([]byte, error) {
				return exec.CommandContext(ctx, "systemctl", "list-units", "--state=failed", "--plain", "--no-legend").Output()
			}
		}
		raw, err := run(ctx)
		if err != nil {
			return nil, fmt.Errorf("systemctl list-units: %w", err)
		}
		var names []string
		for _, l := range strings.Split(string(raw), "\n") {
			if fl := strings.Fields(strings.TrimLeft(l, "● ")); len(fl) > 0 {
				names = append(names, fl[0])
			}
		}
		s := Signal{Key: "host.units", Firing: len(names) > 0}
		if s.Firing {
			total, more := len(names), ""
			if total > 10 {
				names, more = names[:10], fmt.Sprintf(" and %d more", total-10)
			}
			s.Text = fmt.Sprintf("%d system unit(s) failed: %s%s. See systemctl --failed.", total, strings.Join(names, ", "), more)
		}
		return []Signal{s}, nil
	}}
}

// MutedCauses are the cause names in the setting notify_muted_causes (raw is the row's JSON): the causes whose alerts are raised and listed but not pushed. A row that is absent
// or does not hold a list of names mutes nothing.
func MutedCauses(raw []byte) []string {
	var l []string
	if json.Unmarshal(raw, &l) != nil {
		return nil
	}
	return l
}
