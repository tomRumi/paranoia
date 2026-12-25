// Package moves is the deputy-owner's hand on the engine: the move and re-run commands the board sends for the owner, sent with the role deputy-owner, which the engine holds to the
// workflow's "Who may move what" table (pkg/engine delegated.go). Nothing here decides what is allowed.
package moves

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
)

const role = "deputy-owner"

// Cards implements actions.MovesAPI.
type Cards struct {
	Engine engine.Engine
	Pool   *pgxpool.Pool
}

type at struct {
	id                        int64
	project, state, blockedIn string
}

func (c Cards) find(ctx context.Context, key string) (a at, err error) {
	i := strings.LastIndexByte(key, '-')
	if i < 0 {
		return a, contract.Refuse(404, "no such card")
	}
	err = c.Pool.QueryRow(ctx, `SELECT c.id, p.slug, c.state, coalesce(c.blocked_from_stage,'') FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.prefix=$1 AND c.no::text=$2`,
		key[:i], key[i+1:]).Scan(&a.id, &a.project, &a.state, &a.blockedIn)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, contract.Refuse(404, "no such card")
	}
	return a, err
}

// CardProject is the slug of the card's project.
func (c Cards) CardProject(ctx context.Context, key string) (string, error) {
	a, err := c.find(ctx, key)
	return a.project, err
}

func (c Cards) send(ctx context.Context, by contract.ActorID, id int64, kind, to, reason string) (string, error) {
	res, err := engine.Apply(ctx, c.Engine, c.Pool, contract.Command{ID: "deputy-" + rand.Text(), Kind: kind, Card: id, ToStage: to, Reason: reason, By: by, Role: role, Asked: contract.OwnerAsked(ctx), Round: -1})
	return res.Message, err
}

// Move moves a card to a stage, or to the Backlog.
func (c Cards) Move(ctx context.Context, by contract.ActorID, key, stage, reason string) (string, error) {
	a, err := c.find(ctx, key)
	if err != nil {
		return "", err
	}
	return c.send(ctx, by, a.id, "move", stage, reason)
}

// Block moves a card to Blocked.
func (c Cards) Block(ctx context.Context, by contract.ActorID, key, reason string) (string, error) {
	return c.Move(ctx, by, key, "blocked", reason)
}

// Unblock moves a Blocked card back to the stage it was blocked in (the Backlog when it has none).
func (c Cards) Unblock(ctx context.Context, by contract.ActorID, key, reason string) (string, error) {
	a, err := c.find(ctx, key)
	if err != nil {
		return "", err
	}
	if a.state != "blocked" {
		return "", contract.Refuse(409, "%s is not blocked", key)
	}
	to := a.blockedIn
	if to == "" {
		to = "backlog"
	}
	return c.send(ctx, by, a.id, "move", to, reason)
}

// Rerun starts the step a Blocked card stopped at once more.
func (c Cards) Rerun(ctx context.Context, by contract.ActorID, key, reason string) (string, error) {
	a, err := c.find(ctx, key)
	if err != nil {
		return "", err
	}
	return c.send(ctx, by, a.id, "rerun", "", reason)
}

// Answer answers the open question of a card for the owner, from the named source. A marked question is picked first, so the engine refuses while one stands.
func (c Cards) Answer(ctx context.Context, by contract.ActorID, key, text, source string) (string, error) {
	a, err := c.find(ctx, key)
	if err != nil {
		return "", err
	}
	var item int64
	if err := c.Pool.QueryRow(ctx, `SELECT coalesce((SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='question' AND status='open' ORDER BY never_alone='', id DESC LIMIT 1),0)`, a.id).Scan(&item); err != nil {
		return "", err
	}
	res, err := engine.Apply(ctx, c.Engine, c.Pool, contract.Command{ID: "deputy-" + rand.Text(), Kind: "answer_for_owner", Card: a.id, Item: item, Option: text, Source: source, By: by, Role: role, Round: -1})
	return res.Message, err
}
