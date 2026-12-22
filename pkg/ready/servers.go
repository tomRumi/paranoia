package ready

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/store"
)

// Plan is what the run gets (design v3 M4 §3): the one read of its inputs (store.PlanInputs, pinned on the run's row), composed by the one rule (environment.Compose). The broker's
// grant, the run's render and this package's readiness check all take it, so the check looks at the servers and secrets the run will actually be given.
func Plan(ctx context.Context, q store.Querier, runID int64) (environment.RunPlan, error) {
	in, err := store.PlanInputs(ctx, q, store.RunPlanKey(runID))
	if err != nil {
		return environment.RunPlan{}, err
	}
	return environment.Compose(in), nil
}

// StdioMissing are the stdio servers a filled slot of ANY step of the run's workflow names that its image does not carry: a project-wide fact the readiness check finds before the
// first run of any role (environment.WorkflowStdioMissing), not part of one step's plan.
func StdioMissing(ctx context.Context, q store.Querier, runID int64) ([]string, error) {
	in, err := store.PlanInputs(ctx, q, store.RunPlanKey(runID))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, f := range environment.WorkflowStdioMissing(in) {
		names = append(names, f.Name)
	}
	return names, nil
}

// TemplatedRef resolves the credential a server names by template (mcp_servers.cred_path and cred_field, migration 0101): "{project}" is the run's project slug and "{agent}" its agent. It returns
// the secret_refs row for the resolved vault path and field. applies is false when the template needs a project and the run has none (the server then gives that run nothing); id is nil when the
// run does have what the template needs but no secret_refs row is there yet (provisioning has not made the token).
func TemplatedRef(ctx context.Context, q store.Querier, pathTpl, fieldTpl, project, agent string) (id *int64, applies bool, err error) {
	if project == "" && strings.Contains(pathTpl+fieldTpl, "{project}") {
		return nil, false, nil
	}
	r := strings.NewReplacer("{project}", project, "{agent}", agent)
	var n int64
	err = q.QueryRow(ctx, `SELECT id FROM ao.secret_refs WHERE bao_path=$1 AND bao_field=$2 AND removed_at IS NULL ORDER BY id LIMIT 1`, r.Replace(pathTpl), r.Replace(fieldTpl)).Scan(&n)
	if err == pgx.ErrNoRows {
		return nil, true, nil
	}
	if err != nil {
		return nil, true, err
	}
	return &n, true, nil
}
