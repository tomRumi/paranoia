package notes

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// verify passes a kept note of a project's memory that the service took on to Kept, with its answer: the deputy-owner has judged it, so it is verified as the deputy-owner's
// (curate.Curator.Kept). A retire, a note of an agent's own notebook and a loop with no Kept have nothing to verify.
func (l *Loop) verify(ctx context.Context, id int64, status, answer string) error {
	if status != "done" || l.Kept == nil {
		return nil
	}
	var slug string
	err := l.DB.QueryRow(ctx, `SELECT coalesce(pr.slug,'') FROM ao.proposals p JOIN ao.runs r ON r.id=p.run_id
		LEFT JOIN ao.projects pr ON pr.id=coalesce(r.project_id, (SELECT id FROM ao.projects WHERE kind='system'))
		WHERE p.id=$1 AND p.name='project_memory' AND p.tool='learn'`, id).Scan(&slug)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && slug == "" {
		return nil
	} else if err != nil {
		return err
	}
	return l.Kept(ctx, slug, answer)
}
