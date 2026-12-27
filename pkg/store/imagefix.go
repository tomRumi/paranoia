package store

import (
	"context"
	"fmt"
)

// MissingProgramRun and MissingProgramBlock begin the reason of a run, and of the card's block, that ended because the image lacks a program.
const (
	MissingProgramRun   = "the environment lacks a program: "
	MissingProgramBlock = "The run's environment lacks "
)

// MissingProgramBlocked is true of a card c that is blocked because its run's image lacks a program.
const MissingProgramBlocked = `c.state='blocked' AND c.blocked_tag='INFRA' AND c.blocked_fix->>'href' LIKE '/projects/%/environment/image#image-advanced'`

// RunLackedProgram is true of a run r that ended because its image lacks a program.
const RunLackedProgram = `r.status='failed' AND r.fail_tag='INFRA' AND r.reason LIKE '` + MissingProgramRun + `%'`

// DeputyImageTriesMax is how many of the deputy-owner's image builds in a row may not succeed before it builds no more.
const DeputyImageTriesMax = 3

// DeputyImageTries counts the deputy-owner's image builds of the project in a row, newest first, that did not succeed: the build failed, or a card still ended on a missing program on
// its image. A build or a recipe version of a person's starts the count again; a running build is not counted yet.
func DeputyImageTries(ctx context.Context, q Querier, project int64) (n int, err error) {
	err = q.QueryRow(ctx, `WITH since AS (SELECT greatest(
			coalesce((SELECT max(b.started_at) FROM ao.project_image_builds b JOIN ao.actors a ON a.id=b.created_by AND a.kind='user' WHERE b.project_id=$1), '-infinity'),
			coalesce((SELECT max(v.created_at) FROM ao.project_image_versions v JOIN ao.actors a ON a.id=v.created_by AND a.kind='user' WHERE v.project_id=$1), '-infinity')) AS at),
		tries AS (SELECT b.id, b.status='failed' OR EXISTS (SELECT 1 FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id
				WHERE c.project_id=b.project_id AND `+RunLackedProgram+` AND r.image_digest=b.image_digest AND r.created_at>b.started_at) AS bad
			FROM ao.project_image_builds b JOIN ao.actors a ON a.id=b.created_by AND a.name='deputy-owner' AND a.kind='agent'
			WHERE b.project_id=$1 AND b.status<>'running' AND b.started_at>(SELECT at FROM since))
		SELECT count(*) FROM tries WHERE bad AND id > coalesce((SELECT max(id) FROM tries WHERE NOT bad), 0)`, project).Scan(&n)
	return n, err
}

// DeputyImageTriesSpent says in words that the deputy-owner builds this project's image no more; "" while it may.
func DeputyImageTriesSpent(ctx context.Context, q Querier, project int64, slug, recipePage string) (string, error) {
	n, err := DeputyImageTries(ctx, q, project)
	if err != nil || n < DeputyImageTriesMax {
		return "", err
	}
	return fmt.Sprintf("The deputy-owner's last %d image builds of project %s did not succeed (a build failed, or a card still lacked a program after it), so it builds no more. The owner is next: %s", n, slug, recipePage), nil
}
