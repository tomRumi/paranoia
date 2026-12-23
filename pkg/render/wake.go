package render

import (
	"context"
	"fmt"
	"strings"

	"agent_orchestrator/pkg/contract"
)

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
	case sp.Verb == "deliver":
		return fmt.Sprintf("You are woken again on card %s (stage %s, node %s). Read /inbox/history.md: its newest entries say why.", x.Key, x.Stage, x.nodeName(r, ctx))
	}
	return fmt.Sprintf("Card %s (%q) entered %s. Node: %s. Read /inbox/history.md for the card and what has happened to it.", x.Key, x.Title, x.Stage, x.nodeName(r, ctx))
}
