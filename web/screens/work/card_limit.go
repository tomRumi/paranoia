package work

import (
	"context"
	"strings"

	"agent_orchestrator/pkg/blockfix"
	"agent_orchestrator/pkg/runlimit"
	"agent_orchestrator/pkg/store"
)

// rowLimit is the limit of an activity row that reports a retried run: runs.limit_hit as stored, and read.
type rowLimit struct {
	limit string
	Limit *runlimit.Hit
}

func (l *rowLimit) readLimit() { l.Limit = runlimit.Parse([]byte(l.limit)) }

// blockLimit is set when the latest run of a Blocked card reached a limit of its container or filled the disk.
type blockLimit struct {
	Limit     *runlimit.Hit
	LimitHref string
}

// blockNotes adds to a Blocked card's banner what the block's link does not say by itself. FixHref is set before.
func (w *W) blockNotes(ctx context.Context, cp *cardPage, cardID int64) {
	if blockfix.IsImageRecipe(cp.FixHref) {
		cp.ImageNote = blockfix.SameImageNote(store.ImageChangedSinceCardRun(ctx, w.DB, cardID))
	}
	var limit []byte
	w.DB.QueryRow(ctx, `SELECT limit_hit FROM ao.runs WHERE card_id=$1 ORDER BY id DESC LIMIT 1`, cardID).Scan(&limit) // no run: no limit
	cp.Limit = runlimit.Parse(limit)
	if l := cp.Limit; l != nil && !l.Limit() && strings.Contains(cp.BlockedText, l.DiskWords()) { // the block's reason is that sentence already
		cp.Limit = nil
	}
	if href := runlimit.Href(cp.Slug); cp.Limit != nil && cp.Limit.Limit() && cp.FixHref != href { // the block links elsewhere: the limit keeps a link of its own
		cp.LimitHref = href
	}
}
