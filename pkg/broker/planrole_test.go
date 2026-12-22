package broker

import (
	"context"
	"testing"

	"agent_orchestrator/pkg/ready"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The broker reads a run's plan as its own database role (ao_broker), not as the owner of the tables: every table the plan is composed from must be granted to it. A project
// target with no grant left every run of a fresh 2.1.15 install blocked with "permission denied for table project_targets" (journeys 2026-11-29, R1).
func TestTheBrokerRoleCanReadARunsPlan(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	if _, err := w.pool.Exec(ctx, `INSERT INTO ao.project_targets(project_id,name,may_change,tool_server_id)
		SELECT r.project_id,'site',true,(SELECT id FROM ao.mcp_servers WHERE name='site') FROM ao.runs r WHERE r.id=$1`, w.runID); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(w.dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error { _, err := c.Exec(ctx, `SET ROLE ao_broker`); return err }
	bp, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bp.Close)
	if _, err := ready.Plan(ctx, bp, w.runID); err != nil {
		t.Fatalf("the broker's role cannot read the run's plan: %v", err)
	}
}
