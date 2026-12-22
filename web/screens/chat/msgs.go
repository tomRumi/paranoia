package chat

import (
	"strconv"
	"strings"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/web/screens/runs"
)

// MsgVM is one message as drawn.
type MsgVM struct {
	Role    string
	Paras   []string
	Body    string
	RunID   int64
	Pending bool
	Pics    []PicVM     // the pictures sent with a user message
	Lines   []runs.Line // a pending turn's live log: its words and tool calls so far (the last liveMax), drawn as the run page draws them
	// Research is question or answer for a research line: drawn as a block to read under its header, in paragraphs as an agent's answer is
	Research string
	// Screen is what the screen said of a research answer (scored, flagged, unscreened; "" none, the screen switched off), Score its score in two places ("" when not scored), and
	// ScreenReason why it was not scored. A flagged answer is drawn "suspect", an unscreened one "unscreened"; both are still drawn whole.
	Screen, Score, ScreenReason string
}

// Msgs turns the thread into what is drawn: an agent's answer in paragraphs. A turn that ended without an answer has its system line (pkg/chat), so nothing is inferred here.
func Msgs(ms []chat.Message) []MsgVM {
	var out []MsgVM
	for _, m := range ms {
		v := MsgVM{Role: m.Role, Body: m.Body, RunID: m.RunID, Pending: m.Pending, Pics: pics(m.Attachments), Research: m.Research, Screen: m.ScreenOutcome, ScreenReason: m.ScreenReason}
		if m.ScreenScore != nil {
			v.Score = strconv.FormatFloat(*m.ScreenScore, 'f', 2, 64)
		}
		if m.Role == "agent" || m.Research != "" {
			for _, p := range strings.Split(strings.TrimSpace(m.Body), "\n\n") {
				v.Paras = append(v.Paras, p)
			}
		}
		out = append(out, v)
	}
	return out
}
