package chat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ShortBounds gives every podman call the bound d, until the returned func puts them back.
func ShortBounds(d time.Duration) func() {
	i, r, s := inspectBound, removeBound, startBound
	inspectBound, removeBound, startBound = d, d, d
	return func() { inspectBound, removeBound, startBound = i, r, s }
}

// New stores a session with no message, as the page did before a session began with its first one; the tests of the turns use it.
func (c *Chats) New(ctx context.Context, agent string, by int64) (int64, error) {
	var id int64
	err := c.R.DB.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, created_by) SELECT a.id, $2 FROM ao.agents a WHERE a.name=$1 AND `+live+` RETURNING id`, agent, by).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("there is no agent %s to chat with", agent)
	}
	if err == nil && c.Research != nil {
		err = c.Research.EndOthers(ctx, agent, by, id)
	}
	return id, err
}

// Open is the newest session, stored when there is none.
func (c *Chats) Open(ctx context.Context, agent string, by int64) (int64, error) {
	if id, err := c.Newest(ctx, agent, by); err != nil || id != 0 {
		return id, err
	}
	return c.New(ctx, agent, by)
}

// CutMiddle is what an answer too long for its place goes through.
var CutMiddle = cutMiddle
