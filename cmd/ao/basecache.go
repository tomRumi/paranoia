package main

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/basecache"
	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/launcher"
)

// buildCaches fills and cleans the projects' shared build caches (PAR-180).
func buildCaches(pool *pgxpool.Pool, w *launcher.Walls, runDir, instance string, adm broker.AdminClient) *basecache.Builder {
	b := &basecache.Builder{DB: pool, Walls: w, RunDir: runDir, Instance: instance, CI: ciCode(pool, adm), DiskUsed: diskUsedPercent,
		CIStale: func(ctx context.Context) time.Duration { return ciStale(ctx, pool) },
		Snapshot: func(ctx context.Context, project, work string) error {
			gs := gitStore()
			if gs == nil {
				return nil
			}
			gs.Remote = gitRemote(pool)
			return gs.Snapshot(ctx, project, "", work)
		}}
	return b
}
