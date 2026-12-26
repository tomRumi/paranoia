package chat

import (
	"html/template"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/blockfix"
	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/richtext"
	"agent_orchestrator/pkg/screen"
	"agent_orchestrator/web/screens/runs"
)

// MsgVM is one message as drawn.
type MsgVM struct {
	Role    string
	Rich    template.HTML // what an agent wrote, formatted; "" for a text drawn as typed
	Paras   []string      // a research answer the screen did not pass: as written, with nothing to press
	Body    string
	RunID   int64
	Pending bool
	Stop    bool        // the waiting message that carries the Stop button
	Stopped bool        // the line that says a message was stopped: not a failure
	Pics    []PicVM     // the pictures sent with a user message
	Lines   []runs.Line // a pending turn's live log: its words and tool calls so far (the last liveMax), drawn as the run page draws them
	// Research is question or answer for a research line: drawn as a block to read under its header, in paragraphs as an agent's answer is
	Research string
	// Screen is what the screen said of a research answer (scored, flagged, unscreened; "" none, the screen switched off), Score its score in two places ("" when not scored), and
	// ScreenReason why it was not scored. A flagged answer is drawn "suspect", an unscreened one "unscreened"; both are still drawn whole.
	Screen, Score, ScreenReason string
	// FixHref and FixLabel are the page that fixes why a turn's system line says it failed; "" when there is none.
	FixHref, FixLabel string
	At                *chat.PageRef // the page a user message was sent from
	Access            bool          // a line about the session's access, or about a run without source: not a failure
	Note              bool          // a line about memory notes set aside: plain, its lines kept
}

// Msgs turns the thread into what is drawn: an agent's answer formatted. A turn that ended without an answer has its system line (pkg/chat), so nothing is inferred here.
func Msgs(ms []chat.Message) []MsgVM {
	var out []MsgVM
	for _, m := range ms {
		v := MsgVM{Role: m.Role, Body: m.Body, RunID: m.RunID, Pending: m.Pending, Pics: pics(m.Attachments), Research: m.Research, Stopped: m.Stopped, At: m.Page, Note: m.Note, Screen: m.ScreenOutcome, ScreenReason: m.ScreenReason}
		if m.ScreenScore != nil {
			v.Score = strconv.FormatFloat(*m.ScreenScore, 'f', 2, 64)
		}
		v.Access = m.Role == "system" && (strings.HasPrefix(m.Body, chat.AccessLine) || strings.HasPrefix(m.Body, chat.SourceLine))
		if m.Role == "system" && !v.Access && !m.Note { // a turn refused before its run was made has no run and may still name an image
			v.FixHref, v.FixLabel = blockfix.For("", "", m.Body)
		}
		suspect := m.ScreenOutcome == string(screen.Flagged) || m.ScreenOutcome == string(screen.Unscreened)
		if (m.Role == "agent" || m.Research != "") && !suspect && strings.TrimSpace(m.Body) != "" {
			v.Rich = richtext.HTML(m.Body)
		} else if m.Research != "" {
			for _, p := range strings.Split(strings.TrimSpace(m.Body), "\n\n") {
				v.Paras = append(v.Paras, p)
			}
		}
		out = append(out, v)
	}
	return out
}
