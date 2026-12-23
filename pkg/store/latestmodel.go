package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/agents"
)

// OfferedModelsSQL is the ids a provider has switched on, as a text array, in a query whose agent version row is `av`.
const OfferedModelsSQL = `ARRAY(SELECT o.model FROM ao.provider_models o WHERE o.provider_id=av.provider_id AND o.enabled AND o.removed_at IS NULL)`

// RunModel is the ONE place the exact model of a new run is picked (card runs: pkg/engine; chat and check runs: pkg/chat). model and family are the agent version's; with no family it is
// the saved id, else the newest model of the family the provider has switched on now. None switched on is a refusal that says why.
func RunModel(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, providerID int64, model, family string) (string, error) {
	if family == "" {
		return model, nil
	}
	var provider string
	var offered []string
	if err := q.QueryRow(ctx, `SELECT av.name, `+OfferedModelsSQL+` FROM (SELECT id AS provider_id, name FROM ao.providers WHERE id=$1) av`, providerID).Scan(&provider, &offered); err != nil {
		return "", err
	}
	if m := agents.LatestModel(family, offered); m != "" {
		return m, nil
	}
	return "", contract.Refuse(409, "%s", agents.NoLatestWords(family, provider))
}
