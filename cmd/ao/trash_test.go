package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/launcher"
)

const mib = 1 << 20

func dayAgo(n int) string { return time.Now().UTC().AddDate(0, 0, -n).Format("2006-01-02") }

// trashBox is a run folder with one MiB in the trash of each of the days, on a made-up disk of 100 MiB that holds base MiB besides the trash.
func trashBox(t *testing.T, pool *pgxpool.Pool, base int, days ...int) *cleaner {
	t.Helper()
	root := t.TempDir()
	for _, n := range days {
		p := filepath.Join(root, "trash", dayAgo(n), "ws-x", "f")
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, make([]byte, mib), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &cleaner{pool: pool, runDir: root, disk: func(string) (uint64, uint64, error) {
		return uint64(base*mib) + uint64(launcher.DiskBytes(filepath.Join(root, "trash"))), 100 * mib, nil
	}}
}

// left is which of the days (by age) are still in trash.
func left(c *cleaner, days ...int) (out []int) {
	for _, n := range days {
		if present(c.runDir, "trash/"+dayAgo(n)) {
			out = append(out, n)
		}
	}
	return out
}

func wipedRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT h.summary FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.action='trash.wiped_early' AND h.kind='infra' AND a.name='system' ORDER BY h.id`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func setStop(t *testing.T, ctx context.Context, pool *pgxpool.Pool, value string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO ao.settings(key, value) VALUES ('disk_stop_pct', $1::jsonb) ON CONFLICT (key) DO UPDATE SET value=excluded.value`, value); err != nil {
		t.Fatal(err)
	}
}

func same(a []int, b ...int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// PAR-269 A1, A2: the full clean-up wipes the oldest days until the disk is under the line, or until today's and yesterday's are left; each day once, with one line and one history row.
func TestTrashGivesWayWhileTheDiskIsOverTheLine(t *testing.T) {
	ctx, pool := seeded(t, "rw", 960)
	setStop(t, ctx, pool, "90")
	c := trashBox(t, pool, 76, 0, 1, 2, 3, 4, 5)
	podman := filepath.Join(t.TempDir(), "podman")
	os.WriteFile(podman, []byte("#!/bin/sh\n"), 0o755)
	t.Setenv("AO_HOLDER_IMAGE", "")
	c.w = &launcher.Walls{Step: launcher.Step{Podman: podman, RunDir: c.runDir, Instance: "t"}}

	lines, _ := c.all(ctx, time.Minute, false)
	if got := left(c, 0, 1, 2, 3, 4, 5); !same(got, 0, 1, 2) {
		t.Fatalf("under the line after the three oldest: left %v (%v)", got, lines)
	}
	rows := wipedRows(t, ctx, pool)
	if len(rows) != 3 {
		t.Fatalf("one history row per day: %q", rows)
	}
	for i, n := range []int{5, 4, 3} {
		for _, want := range []string{dayAgo(n), "1 MB", "% full", "from 80 % on"} {
			if !strings.Contains(rows[i], want) {
				t.Errorf("row %d lacks %q: %s", i, want, rows[i])
			}
		}
		if k := strings.Count(strings.Join(lines, "\n"), rows[i]); k != 1 {
			t.Errorf("row %d is %d times in the output %q", i, k, lines)
		}
	}
	more, _ := c.all(ctx, time.Minute, false)
	if strings.Contains(strings.Join(more, "\n"), "wiped early") || len(wipedRows(t, ctx, pool)) != 3 {
		t.Fatalf("the next clean-up repeats it: %v", more)
	}

	full := trashBox(t, pool, 95, 0, 1, 2, 3, 4, 5)
	if _, err := full.trashEarly(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := left(full, 0, 1, 2, 3, 4, 5); !same(got, 0, 1) {
		t.Fatalf("today and yesterday stay on a disk that stays full: left %v", got)
	}

	setStop(t, ctx, pool, "95")
	moved := trashBox(t, pool, 81, 0, 1, 2, 3, 4, 5)
	if _, err := moved.trashEarly(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := left(moved, 0, 1, 2, 3, 4, 5); !same(got, 0, 1, 2) {
		t.Fatalf("the line moves with disk_stop_pct (85): left %v", got)
	}
}

// PAR-269 A2: a pass that runs out of time during a wipe still records it, starts no other day, and leaves the next pass free to go on.
func TestTrashWipeIsRecordedWhenThePassRanOutOfTime(t *testing.T) {
	ctx, pool := seeded(t, "rw", 961)
	c := trashBox(t, pool, 95, 2, 3, 4)
	disk := c.disk
	short, cancel := context.WithCancel(ctx)
	c.disk = func(p string) (uint64, uint64, error) { cancel(); return disk(p) }
	lines, err := c.trashEarly(short, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := left(c, 2, 3, 4); !same(got, 2, 3) || len(wipedRows(t, ctx, pool)) != 1 || !strings.Contains(strings.Join(lines, "\n"), "out of time") {
		t.Fatalf("left %v, rows %q, lines %q", got, wipedRows(t, ctx, pool), lines)
	}
	c.disk = disk
	if _, err := c.trashEarly(ctx, false); err != nil || len(left(c, 2, 3, 4)) != 0 {
		t.Fatalf("the next pass goes on: %v, left %v", err, left(c, 2, 3, 4))
	}
}

// PAR-269 A2: a day that cannot be wiped is reported, gets no history row, and the next one is tried.
func TestTrashThatCannotBeWipedGetsNoRecord(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can delete from a read-only folder")
	}
	ctx, pool := seeded(t, "rw", 962)
	c := trashBox(t, pool, 95, 2, 3)
	trash := filepath.Join(c.runDir, "trash")
	os.Chmod(trash, 0o500)
	t.Cleanup(func() { os.Chmod(trash, 0o700) })
	_, err := c.trashEarly(ctx, false)
	if err == nil || !strings.Contains(err.Error(), dayAgo(3)) || !strings.Contains(err.Error(), dayAgo(2)) || len(wipedRows(t, ctx, pool)) != 0 {
		t.Fatalf("err %v, rows %q", err, wipedRows(t, ctx, pool))
	}
}

// PAR-269 A3: nothing goes early under the line, without a reading of the disk or the setting, in a dry run, or while another clean-up is at it.
func TestNoTrashGoesEarlyWithoutCause(t *testing.T) {
	ctx, pool := seeded(t, "rw", 963)
	check := func(name string, c *cleaner, dry, fails bool) string {
		t.Helper()
		lines, err := c.trashEarly(ctx, dry)
		if (err != nil) != fails {
			t.Errorf("%s: err %v", name, err)
		}
		if got := left(c, 2, 3); !same(got, 2, 3) || len(wipedRows(t, ctx, pool)) != 0 {
			t.Errorf("%s: left %v, rows %q", name, got, wipedRows(t, ctx, pool))
		}
		return strings.Join(lines, "\n")
	}
	check("under the line", trashBox(t, pool, 70, 2, 3), false, false)

	blind := trashBox(t, pool, 95, 2, 3)
	blind.disk = func(string) (uint64, uint64, error) { return 0, 0, errors.New("no reading") }
	check("disk unreadable", blind, false, true)

	for _, v := range []string{`"high"`, `10`, `101`} {
		setStop(t, ctx, pool, v)
		check("disk_stop_pct "+v, trashBox(t, pool, 95, 2, 3), false, true)
	}
	setStop(t, ctx, pool, "90")

	dry := check("dry run", trashBox(t, pool, 95, 2, 3), true, false)
	if !strings.Contains(dry, "would be: Trash of "+dayAgo(3)) || !strings.Contains(dry, "would be: Trash of "+dayAgo(2)) {
		t.Errorf("the dry run names the days: %q", dry)
	}
	// 78 + an overdue day + two young ones = 81 %: the overdue one and day 3 are enough
	est := check("dry run estimate", trashBox(t, pool, 78, 2, 3, 20), true, false)
	if !strings.Contains(est, dayAgo(3)) || strings.Contains(est, dayAgo(2)) || strings.Contains(est, dayAgo(20)) {
		t.Errorf("the dry run counts the sizes off the used space: %q", est)
	}

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext($1))`, trashLock); err != nil {
		t.Fatal(err)
	}
	check("another clean-up is at it", trashBox(t, pool, 95, 2, 3), false, false)
}
