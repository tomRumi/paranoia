package engine

import (
	"context"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/store"
)

// imageChanged is true of a card c (of project p) that is blocked on a missing program, whose newest run had another image than the project's env holds now, and that no run or
// re-run has tried on this one; now is that image's digest. A card with a Decision waiting stays: what it waits for is its owner's.
const imageChanged = `FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id AND p.archived_at IS NULL
	JOIN LATERAL (SELECT env_version_id, image_digest FROM ao.runs WHERE card_id=c.id ORDER BY id DESC LIMIT 1) r ON true
	JOIN ao.env_versions ev ON ev.id=r.env_version_id JOIN ao.envs e ON e.id=ev.env_id JOIN ao.env_versions now ON now.id=e.current_version_id
	WHERE ` + store.MissingProgramBlocked + ` AND c.engine_node IS NOT NULL AND now.image_digest<>'' AND r.image_digest<>'' AND r.image_digest<>now.image_digest
	AND NOT EXISTS (SELECT 1 FROM ao.runs r WHERE r.card_id=c.id AND ` + store.RunLackedProgram + ` AND r.image_digest=now.image_digest)
	AND NOT EXISTS (SELECT 1 FROM ao.history h WHERE h.card_id=c.id AND h.action='card.rerun' AND h.after->>'image'=now.image_digest)
	AND NOT EXISTS (SELECT 1 FROM ao.decisions d WHERE d.card_id=c.id AND d.status='waiting')`

// rerunOnNewImage starts the step of each card blocked on a missing program again once its project's image has changed, whoever changed it: once per image. A card a person
// stopped is left alone; a project's pause and limits hold the re-run card as they hold any other.
func (e *eng) rerunOnNewImage(ctx context.Context) error {
	rows, err := e.pool.Query(ctx, `SELECT c.id `+imageChanged+` ORDER BY c.id`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := e.rerunCardOnNewImage(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func (e *eng) rerunCardOnNewImage(ctx context.Context, id int64) error {
	ptx, err := e.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer ptx.Rollback(context.Background())
	if _, err := ptx.Exec(ctx, `SELECT id FROM ao.cards WHERE id=$1 FOR UPDATE`, id); err != nil {
		return err
	}
	var post after
	tx := Tx{ptx, ctx, &post}
	err = guard(func() error {
		var image string // looked at again under the card's lock
		if err := tx.QueryRow(ctx, `SELECT now.image_digest `+imageChanged+` AND c.id=$1`, id).Scan(&image); err == pgx.ErrNoRows {
			return nil
		} else if err != nil {
			return err
		}
		c := e.loadCard(tx, id)
		if ownerStopped(tx, c) {
			return nil
		}
		c.image = image
		e.runAgain(tx, c, e.cardGraph(ctx, tx, c), 0, ": the project's image changed since the run that lacked a program")
		notify(tx)
		return nil
	})
	if err != nil {
		return err
	}
	if err := ptx.Commit(ctx); err != nil {
		return err
	}
	e.afterCommit(&post)
	return nil
}
