package main

import (
	"context"
	"encoding/json"
	"log"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/basecache"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/diskguard"
	"agent_orchestrator/pkg/launcher"
)

// diskStopPercent is the percent of the run folder's disk at which new runs are refused (pkg/ready).
func diskStopPercent(ctx context.Context, db *pgxpool.Pool) int {
	stop := 90 // readiness' own default when the setting is absent (pkg/ready host.go)
	var raw []byte
	if db.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key='disk_stop_pct'`).Scan(&raw) == nil {
		json.Unmarshal(raw, &stop)
	}
	return stop
}

// diskRecord notes what a prepared run's folders hold, which the disk guard counts from. A run without the note is not guarded, and the guard says so.
func diskRecord(s *launcher.Step) func(context.Context, contract.WakeSpec) {
	return func(ctx context.Context, sp contract.WakeSpec) {
		folders, err := diskguard.Folders(ctx, s, sp)
		if err == nil {
			err = diskguard.Start(ctx, s.RunDir, sp.Name, folders)
		}
		if err != nil {
			log.Printf("disk guard: %s is not guarded: %v", sp.RunKey, err)
		}
	}
}

func diskGuard(db *pgxpool.Pool, w *launcher.Walls, lg *log.Logger) *diskguard.Guard {
	volumes := func(ctx context.Context) (paths []string) {
		out, err := w.Pod(ctx, "volume", "ls", "--filter", "label="+launcher.ScratchLabel+"=1", "--format", "{{.Mountpoint}}")
		if err != nil {
			lg.Printf("disk guard: the research volumes: %v", err)
			return nil
		}
		return strings.Fields(out)
	}
	return &diskguard.Guard{DB: db, Box: diskguard.Podman{Step: &w.Step}, RunDir: w.RunDir, Log: lg,
		Line:  func(ctx context.Context) int { return diskStopPercent(ctx, db) },
		Parts: diskguard.RunDirParts(w.RunDir, basecache.DirName, volumes)}
}
