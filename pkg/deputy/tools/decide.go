package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/deputy"
)

func init() {
	Classes[contract.DecideNotesTool] = "read" // classed read so that a read-only run may decide; only a deciding run may call it (onlyDecides)
	defs[contract.DecideNotesTool] = def{"Keep or drop one memory note given in your message, by its id, with one line why. Only a run that was started to decide memory notes may call it, and only for the notes it was given.",
		`{"type":"object","properties":{"id":{"type":"integer","minimum":1},"keep":{"type":"boolean"},"reason":{"type":"string","maxLength":300}},"required":["id","keep","reason"]}`, (*Server).decideNote}
}

// onlyDecides: a run that decides memory notes or curates the memory has its one tool and nothing else, and no other run has any of these.
func onlyDecides(by deputy.Caller, name string) error {
	only, does := "", "curates the memory"
	switch {
	case by.Decides:
		only, does = contract.DecideNotesTool, "decides memory notes"
	case by.Curates == "decide":
		only = contract.CurateNoteTool
	case by.Curates == "merge":
		only = contract.SubmitPagesTool
	}
	switch {
	case only == name:
		return nil
	case only != "":
		return fmt.Errorf("refused: this run %s; it has %s and nothing else, so %s was not done", does, only, name)
	case name == contract.DecideNotesTool || name == contract.CurateNoteTool || name == contract.SubmitPagesTool:
		return fmt.Errorf("refused: only a run started to work on memory notes may call %s", name)
	}
	return nil
}

// decideNote keeps or drops one memory note (PAR-178). The run must be a deciding run that has read neither the open web nor research and that nobody typed into, and the note one that
// waits for this run's chat: a late call of an earlier try, another batch's note and a note already decided change nothing.
func (s *Server) decideNote(ctx context.Context, by deputy.Caller, raw json.RawMessage) (string, error) {
	var in struct {
		ID     int64  `json:"id"`
		Keep   bool   `json:"keep"`
		Reason string `json:"reason"`
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	if !by.Decides || by.OpenEgress || by.ResearchMarked || by.Asked {
		return "", fmt.Errorf("refused: memory notes are decided by a run of their own, which nobody typed into and which read neither the open web nor research")
	}
	status, action := "dropped", "memory.dropped"
	if in.Keep {
		status, action = "kept", "memory.kept"
	}
	reason := strings.Join(strings.Fields(in.Reason), " ")
	if len(reason) > 300 {
		reason = cut.At(reason, 300)
	}
	// the history row says that the deputy-owner decided it, never the note's text or the reason (the history is read by query_db)
	tag, err := s.DB.Exec(ctx, `WITH d AS (UPDATE ao.proposals SET status=$3, verdict_reason=$4, decided_at=now(), decided_by=(SELECT id FROM ao.actors WHERE name=$5)
			WHERE id=$1 AND kind='note' AND status='queued' AND deciding_chat=$2 RETURNING id, chat_id, run_id, decided_by)
		INSERT INTO ao.history(actor_id, kind, action, run_id, summary) SELECT decided_by, 'run', $6, run_id, format('The deputy-owner decided memory note %s of session %s', id, chat_id) FROM d`,
		in.ID, by.ChatID, status, reason, deputy.Agent, action)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() != 1 {
		return "", fmt.Errorf("refused: %d is not a memory note waiting for this run's decision", in.ID)
	}
	return fmt.Sprintf("note %d: %s", in.ID, status), nil
}
