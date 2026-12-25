package engine

import (
	"context"
	"errors"

	"agent_orchestrator/pkg/contract"
)

// StartLabel is the option of the deputy-owner's "Start X next?" Decision that starts the card (pkg/deputy/runs).
const StartLabel = "Start"

// startsProposed: this command presses Start on a proposal.
func startsProposed(ctx context.Context, tx Tx, cmd contract.Command) bool {
	if cmd.Kind != "decide" || cmd.Option != StartLabel {
		return false
	}
	var is bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.deputy_wakes w JOIN ao.inbox_items i ON i.decision_id=w.decision_id WHERE i.id=$1 AND i.card_id=$2 AND w.kind='prepare')`, cmd.Item, cmd.Card).Scan(&is)
	return err == nil && is
}

// startProposed moves the card into the first stage the sender may start it in, as the sender's own move. why is a refusal of that move, in words.
func (e *eng) startProposed(tx Tx, c *card, cmd contract.Command, manifest *manifestOut) (why string, err error) {
	if c.State != "idle" {
		return c.key() + " is not in the Backlog any more.", nil
	}
	_, g := e.currentVersion(tx, c.Project)
	backlog := g.Implicit["backlog"].Key
	move := cmd
	move.Kind, move.Option, move.Reason = "move", "", "Start pressed on the deputy-owner's proposal"
	for _, s := range g.Stages() {
		if !s.Implicit && g.Placeable(s.Key) && g.CanMove(cmd.Role, backlog, s.Key) {
			move.ToStage = s.Key
			break
		}
	}
	if move.ToStage == "" {
		return "the workflow lets nobody start " + c.key() + " from the Backlog.", nil
	}
	_, err = e.move(tx, c, move, manifest)
	var ref contract.Refusal
	if errors.As(err, &ref) && ref.Code == 409 {
		return ref.Text, nil
	}
	return "", err
}
