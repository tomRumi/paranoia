package store

import "context"

// ImageChangedSinceRun is true when the image the run had is no longer the image its project's environment holds: the owner pinned or built another since. A run or an environment with no
// image digest says nothing changed.
func ImageChangedSinceRun(ctx context.Context, q Querier, run int64) bool {
	var changed bool
	err := q.QueryRow(ctx, `SELECT coalesce(r.image_digest,'') <> coalesce(cur.image_digest,'') FROM ao.runs r JOIN ao.env_versions ev ON ev.id=r.env_version_id
		JOIN ao.envs e ON e.id=ev.env_id JOIN ao.env_versions cur ON cur.id=e.current_version_id WHERE r.id=$1`, run).Scan(&changed)
	return err == nil && changed
}

// ImageChangedSinceCardRun is ImageChangedSinceRun for the card's latest run (a card with none: false).
func ImageChangedSinceCardRun(ctx context.Context, q Querier, card int64) bool {
	var run int64
	if q.QueryRow(ctx, `SELECT coalesce(max(id),0) FROM ao.runs WHERE card_id=$1`, card).Scan(&run) != nil || run == 0 {
		return false
	}
	return ImageChangedSinceRun(ctx, q, run)
}
