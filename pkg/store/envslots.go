package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ProjectEnvChange writes the next version of the project's own environment with ch applied (NewEnvVersion), when only reports true. only reads the current version of that env
// in the same transaction (a constant SQL condition of the caller on the env_versions row aliased ev, e.g. "cardinality(ev.skills)=0"), so a write "only where nothing is set yet" cannot race a save.
// It returns the version made, or 0 when only was false or the project has no environment.
func ProjectEnvChange(ctx context.Context, q Execer, slug, only string, by int64, ch EnvChange) (int, error) {
	if only == "" {
		only = "true"
	}
	var env int64
	var ok bool
	err := q.QueryRow(ctx, `SELECT e.id, `+only+` FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE p.slug=$1 FOR UPDATE OF e`, slug).Scan(&env, &ok)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("the environment of the project %s: %w", slug, err)
	}
	if !ok {
		return 0, nil
	}
	return NewEnvVersion(ctx, q, env, by, ch)
}
