package render

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/runlimit"

	"github.com/jackc/pgx/v5"
)

// limitNotice is what the agent is told when its own latest run on the card, or in the chat session, that started and ended reached a limit of its container (PAR-231) or filled the disk (PAR-30): a paragraph of its own after everything else,
// "" otherwise.
func (r *Renderer) limitNotice(ctx context.Context, x *run) (string, error) {
	var raw []byte
	err := r.Pool.QueryRow(ctx, `SELECT p.limit_hit FROM ao.runs p JOIN ao.runs cur ON cur.id=$1 AND (p.card_id=cur.card_id OR p.chat_id=cur.chat_id) AND p.agent_id=cur.agent_id AND p.id<cur.id
		WHERE p.started_at IS NOT NULL AND p.ended_at IS NOT NULL ORDER BY p.id DESC LIMIT 1`, x.ID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if h := runlimit.Parse(raw); err == nil && h != nil {
		where := "on this card"
		if x.CardID == 0 {
			where = "in this session"
		}
		return "\n\n" + h.Notice(where), nil
	}
	return "", err
}

// wakeText is what the agent is told: the fact of the wake, or the message it was woken with. resumed says the run continues an earlier one on the card; note is the words about the
// pictures of a chat message (attachmentFiles), which only a run with no card is given.
func (r *Renderer) wakeText(ctx context.Context, x *run, sp contract.WakeSpec, resumed bool, note string) string {
	switch {
	case x.CardID == 0 && (sp.Message != "" || note != ""): // a run with no card (a chat turn, a deputy-owner check, pkg/chat) is told its message as it is: the owner's words, or the check's facts
		if sp.Message == "" { // pictures alone
			return strings.TrimSpace(note)
		}
		return sp.Message + note
	case sp.Nudge && sp.Message != "": // the engine's own words (pkg/engine nudgeText)
		return sp.Message
	case sp.Message != "":
		return r.answerer(ctx, x.CardID, sp.Message) + " answered your question:" + spokenText(sp.Message)
	case sp.Verb == "deliver" && resumed:
		return fmt.Sprintf("You are woken again on card %s (stage %s, node %s). Read /inbox/delta.md: it says what changed.", x.Key, x.Stage, x.nodeName(r, ctx))
	}
	return fmt.Sprintf("Card %s (%q) entered %s. Node: %s. Read /inbox/history.md for the card and what has happened to it.", x.Key, x.Title, x.Stage, x.nodeName(r, ctx))
}

// message is the wake message's text: what this wake is, how a resumed one reads, and Paranoia's own notice.
func (r *Renderer) message(ctx context.Context, x *run, sp contract.WakeSpec, resumed bool, note string) (string, error) {
	text := r.wakeText(ctx, x, sp, resumed, note)
	if resumed && !sp.Nudge {
		text += " " + resumedLine
	}
	notice, err := r.limitNotice(ctx, x)
	return text + notice, err // the notice is last, in its own paragraph: never read as part of an owner's answer
}
