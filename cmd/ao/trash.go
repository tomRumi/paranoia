package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/ops"
)

// trashLock is the advisory lock of the early wipe: serve and `ao janitor` can run at once, and a day is recorded once.
const trashLock = "ao.trash.early"

// trashEarly wipes whole days of trash before their time while the disk is at or over the line where the disk alert opens, the oldest first, reading the disk before each.
// Today's and yesterday's stay (launcher.TrashDays). Without a reading of the disk and of the line nothing goes. Each day that is gone gets one line and one row of the history.
func (c *cleaner) trashEarly(ctx context.Context, dry bool) (lines []string, err error) {
	const late = "trash: this clean-up is out of time, the next one looks at the disk again"
	if ctx.Err() != nil {
		return []string{late}, nil
	}
	conn, err := c.pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("trash: %w", err)
	}
	defer conn.Release()
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, trashLock).Scan(&got); err != nil {
		return nil, fmt.Errorf("trash: %w", err)
	}
	if !got {
		return []string{"trash: another clean-up is looking at the disk"}, nil
	}
	defer func() { // on the connection that holds it, also when the pass ran out of time
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock(hashtext($1))`, trashLock); err != nil {
			conn.Conn().Close(uctx) // a closed connection holds no lock
		}
	}()

	line, err := c.trashLine(ctx)
	if err != nil {
		return nil, fmt.Errorf("trash: nothing is wiped early: %w", err)
	}
	disk := c.disk
	if disk == nil {
		disk = diskUsage
	}
	now := time.Now()
	overdue, early, err := launcher.TrashDays(c.runDir, now)
	if err != nil {
		return nil, fmt.Errorf("trash: nothing is wiped early: %w", err)
	}
	size := func(day string) uint64 { return uint64(launcher.DiskBytes(filepath.Join(c.runDir, "trash", day))) }
	var gone uint64 // a dry run wipes nothing: what would be gone by now is counted off the used space
	if dry {
		for _, day := range overdue {
			gone += size(day)
		}
	}
	var errs []error
	for _, day := range early {
		if ctx.Err() != nil {
			lines = append(lines, late)
			break
		}
		used, total, err := disk(c.runDir)
		if err != nil || total == 0 {
			errs = append(errs, fmt.Errorf("trash: nothing is wiped early: the disk cannot be read: %v", err))
			break
		}
		full := usedPercent(used-min(used, gone), total)
		if full < line {
			break
		}
		n := size(day)
		text := fmt.Sprintf("Trash of %s wiped early: %s. The disk was %d %% full; from %d %% on, trash goes before its %d days are over.", day, trashSize(n), full, line, int(launcher.TrashKeep.Hours()/24))
		if dry {
			gone += n
			lines = append(lines, "would be: "+text)
			continue
		}
		if err := launcher.WipeTrashDay(c.runDir, day); err != nil {
			errs = append(errs, fmt.Errorf("trash of %s could not be wiped: %w", day, err))
			continue
		}
		lines = append(lines, text)
		if err := c.recordWipe(ctx, text); err != nil {
			errs = append(errs, fmt.Errorf("trash of %s is wiped, but the history has no line of it: %w", day, err))
		}
	}
	return lines, errors.Join(errs...)
}

// recordWipe has a time limit of its own: the wipe before it may have used up the pass.
func (c *cleaner) recordWipe(ctx context.Context, text string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := c.pool.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary) SELECT id,'infra','trash.wiped_early',$1 FROM ao.actors WHERE name='system'`, text)
	return err
}

// trashLine is the percent at which the disk alert opens (ops.DiskWarn under disk_stop_pct). A setting that is absent is 90, as for readiness; one that cannot be read or makes no sense is an error.
func (c *cleaner) trashLine(ctx context.Context) (int, error) {
	stop := 90
	var raw []byte
	err := c.pool.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key='disk_stop_pct'`).Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &stop)
	} else if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	if err == nil && (stop <= ops.DiskWarn || stop > 100) {
		err = fmt.Errorf("%d is not a percent over %d", stop, ops.DiskWarn)
	}
	if err != nil {
		return 0, fmt.Errorf("the setting disk_stop_pct cannot be read: %w", err)
	}
	return stop - ops.DiskWarn, nil
}

func trashSize(n uint64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MB", n>>20)
}
