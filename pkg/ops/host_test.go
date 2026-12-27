package ops

import (
	"context"
	"errors"
	"io/fs"
	"strconv"
	"strings"
	"testing"
	"time"

	dom "agent_orchestrator/pkg/domain/settings"
)

var t0 = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func backupFile(at time.Time, ok bool, step, errText string) string {
	return `{"at":"` + at.Format(time.RFC3339) + `","ok":` + strconv.FormatBool(ok) + `,"step":"` + step + `","error":"` + errText + `","snapshot":"s1","offsite":"none"}`
}

func backupCause(file *string, now *time.Time, started time.Time) Cause {
	return Backup{Path: "/x/ao.json", Started: started, Now: func() time.Time { return *now },
		Read: func(string) ([]byte, error) {
			if *file == "" {
				return nil, fs.ErrNotExist
			}
			return []byte(*file), nil
		}}.Cause()
}

func TestBackupCause(t *testing.T) {
	now, file := t0, backupFile(t0.Add(-3*time.Hour), true, "", "")
	c := backupCause(&file, &now, t0.Add(-100*time.Hour))
	if m := sig(t, c); m["backup.failed"].Firing || m["backup.late"].Firing || m["backup.held"].Firing || len(m) != 3 {
		t.Fatalf("a good backup fires: %+v", m)
	}
	file = backupFile(t0.Add(-3*time.Hour), false, "dump", "disk full")
	m := sig(t, c)
	if !m["backup.failed"].Firing || m["backup.failed"].Text != "The nightly backup failed at step dump: disk full" || m["backup.late"].Firing {
		t.Errorf("failed backup: %+v", m)
	}
	now = t0.Add(24 * time.Hour) // the failed run is 27 h old
	if m := sig(t, c); !m["backup.late"].Firing || !strings.Contains(m["backup.late"].Text, "No nightly backup has finished in 26 h") {
		t.Errorf("a backup from 27 h ago is not late: %+v", m)
	}
	now = t0.Add(22*time.Hour + 59*time.Minute) // 25 h 59 min
	if m := sig(t, c); m["backup.late"].Firing {
		t.Errorf("a backup just under 26 h old is late: %+v", m)
	}
}

// A restored install that is not accepted says so with the command, and is no failed backup; a failed run names the missing part within the text the alert keeps.
func TestBackupCauseHeldAndMissingPart(t *testing.T) {
	now := t0
	file := `{"at":"` + t0.Format(time.RFC3339) + `","ok":true,"step":"done","held":true,"accept":"sudo /rel/ops/restore.sh accept"}`
	c := backupCause(&file, &now, t0)
	m := sig(t, c)
	if m["backup.failed"].Firing || !m["backup.held"].Firing || !strings.Contains(m["backup.held"].Text, "waits for your acceptance") || !strings.HasSuffix(m["backup.held"].Text, "sudo /rel/ops/restore.sh accept") {
		t.Errorf("held: %+v", m)
	}
	file = backupFile(t0, false, "parts", "missing from this backup: own connectors (mine). "+strings.Repeat("x", 400))
	m = sig(t, c)
	if !strings.Contains(m["backup.failed"].Text, "own connectors (mine)") || m["backup.held"].Firing {
		t.Errorf("missing part: %+v", m)
	}
}

func TestBackupCauseWithoutAFile(t *testing.T) {
	now, file := t0, ""
	c := backupCause(&file, &now, t0.Add(-25*time.Hour))
	if m := sig(t, c); m["backup.late"].Firing || m["backup.failed"].Firing {
		t.Errorf("a young process with no file fires: %+v", m)
	}
	now = t0.Add(2 * time.Hour) // the process has now run 27 h
	if m := sig(t, c); !m["backup.late"].Firing || m["backup.failed"].Firing {
		t.Errorf("an old process with no file does not fire late: %+v", m)
	}
}

func TestBackupCauseUnreadableFileIsACheckError(t *testing.T) {
	now := t0
	for name, f := range map[string]string{"junk": "not json", "no time": `{"ok":true}`, "bad time": `{"at":"yesterday","ok":true}`} {
		file := f
		if _, err := backupCause(&file, &now, t0).Check(context.Background()); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	read := Backup{Path: "/x", Started: t0, Now: func() time.Time { return t0 }, Read: func(string) ([]byte, error) { return nil, errors.New("permission denied") }}
	if _, err := read.Cause().Check(context.Background()); err == nil {
		t.Error("a read error was no check error")
	}
}

func meminfo(total, avail int) []byte {
	return []byte("MemTotal:       " + strconv.Itoa(total) + " kB\nMemFree:  1 kB\nMemAvailable:   " + strconv.Itoa(avail) + " kB\nBuffers: 1 kB\n")
}

func TestHostMemoryCauseHasAHysteresisBand(t *testing.T) {
	total, avail := 8000000, 4000000
	c := HostMemory{Meminfo: func() ([]byte, error) { return meminfo(total, avail), nil }, Vmstat: func() ([]byte, error) { return []byte("oom_kill 0\n"), nil }, Now: func() time.Time { return t0 }}.Cause()
	if m := sig(t, c); m["host.memory"].Firing || m["host.memory"].Key == "" {
		t.Fatalf("free memory fires: %+v", m)
	}
	avail = 700000 // 8.75%
	m := sig(t, c)
	if !m["host.memory"].Firing || !strings.Contains(m["host.memory"].Text, "683 MB") || !strings.Contains(m["host.memory"].Text, "7812 MB") {
		t.Errorf("low memory: %+v", m["host.memory"])
	}
	avail = 1000000 // 12.5%: between the lines, no verdict
	if m := sig(t, c); m["host.memory"].Key != "" {
		t.Errorf("the band gave a verdict on memory: %+v", m)
	}
	avail = 1200000 // 15%
	if m := sig(t, c); m["host.memory"].Firing || m["host.memory"].Key == "" {
		t.Errorf("15%% did not clear: %+v", m)
	}
}

func TestHostOOMBaselineThenOneHour(t *testing.T) {
	now, kills := t0, 3
	c := HostMemory{Meminfo: func() ([]byte, error) { return meminfo(8000000, 4000000), nil },
		Vmstat:  func() ([]byte, error) { return []byte("nr_free 1\noom_kill " + strconv.Itoa(kills) + "\n"), nil },
		Journal: func(context.Context, []string) ([]byte, error) { return nil, errors.New("no journal") }, Now: func() time.Time { return now }}.Cause()
	if m := sig(t, c); m["host.oom"].Key != "" { // the first reading is a baseline: no verdict
		t.Fatalf("the baseline gave a verdict: %+v", m["host.oom"])
	}
	if m := sig(t, c); m["host.oom"].Key == "" || m["host.oom"].Firing {
		t.Fatalf("an unchanged counter: %+v", m["host.oom"])
	}
	kills, now = 4, t0.Add(time.Minute)
	m := sig(t, c)
	if !m["host.oom"].Firing || !strings.Contains(m["host.oom"].Text, "(4 since boot)") || !strings.Contains(m["host.oom"].Text, "journalctl -k -g oom") {
		t.Errorf("a new kill: %+v", m["host.oom"])
	}
	now = t0.Add(time.Minute + 59*time.Minute)
	if !sig(t, c)["host.oom"].Firing {
		t.Error("cleared before the hour")
	}
	now = t0.Add(time.Minute + 61*time.Minute)
	if m := sig(t, c); m["host.oom"].Firing || m["host.oom"].Key == "" {
		t.Errorf("not cleared after the hour: %+v", m["host.oom"])
	}
}

func TestHostMemoryUnreadableIsACheckError(t *testing.T) {
	c := HostMemory{Meminfo: func() ([]byte, error) { return []byte("MemTotal: 5 kB\n"), nil }, Vmstat: func() ([]byte, error) { return []byte("oom_kill 1\n"), nil }, Now: time.Now}.Cause()
	if _, err := c.Check(context.Background()); err == nil {
		t.Error("a meminfo without MemAvailable was judged")
	}
}

func TestFailedUnitsCause(t *testing.T) {
	out := ""
	c := FailedUnits{Run: func(context.Context) ([]byte, error) { return []byte(out), nil }}.Cause()
	if m := sig(t, c); m["host.units"].Firing || m["host.units"].Key == "" {
		t.Fatalf("no failed unit fires: %+v", m)
	}
	out = "ao-backup.service loaded failed failed Nightly backup\n● nginx.service loaded failed failed web\n"
	m := sig(t, c)
	if !m["host.units"].Firing || !strings.Contains(m["host.units"].Text, "ao-backup.service, nginx.service") {
		t.Errorf("failed units: %+v", m["host.units"])
	}
	var many []string
	for i := 1; i <= 14; i++ {
		many = append(many, "u"+strconv.Itoa(i)+".service loaded failed failed x")
	}
	out = strings.Join(many, "\n")
	if m := sig(t, c); !strings.HasPrefix(m["host.units"].Text, "14 system unit(s) failed: u1.service, ") || !strings.Contains(m["host.units"].Text, "u10.service and 4 more.") || strings.Contains(m["host.units"].Text, "u11.service") {
		t.Errorf("more than ten failed units: %q", m["host.units"].Text)
	}
	bad := FailedUnits{Run: func(context.Context) ([]byte, error) { return nil, errors.New("no systemctl") }}.Cause()
	if _, err := bad.Check(context.Background()); err == nil {
		t.Error("a failing systemctl was no check error")
	}
}

// Every cause the app runs is one of the phone switches of Settings > Notifications (settings.AlertCauses), so none can be left without its switch.
func TestEveryCauseHasAPhoneSwitch(t *testing.T) {
	known := map[string]bool{}
	for _, c := range dom.AlertCauses {
		known[c.Name] = true
	}
	for _, c := range []Cause{EngineCause(nil), ReadinessCause(Probes{}), CICause(nil, nil, nil, 0), Watchdog{}.Cause(), CardSlowCause(nil, nil),
		Backup{}.Cause(), HostMemory{}.Cause(), FailedUnits{}.Cause(), BoxCheck{}.Cause(), {Name: CauseDeputyRuns}, {Name: ProviderLimitName}, {Name: ScreenWaitName}, {Name: ImageProgramName}, {Name: ImageBuildName}} {
		if !known[c.Name] {
			t.Errorf("cause %q has no phone switch", c.Name)
		}
		delete(known, c.Name)
	}
	if len(known) != 0 {
		t.Errorf("switches without a cause: %v", known)
	}
}

func TestMutedCausesReadFromTheSettingRow(t *testing.T) {
	for raw, want := range map[string]string{`["backup","host_units"]`: "backup,host_units", ``: "", `[]`: "", `junk`: "", `"x"`: ""} {
		if got := strings.Join(MutedCauses([]byte(raw)), ","); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
}
