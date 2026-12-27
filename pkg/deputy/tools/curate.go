package tools

// The two tools of a memory curation run (PAR-232, pkg/deputy/curate). Classed read, as decide_notes is, so that a read-only run may call them; only a curation run of the right step
// may (onlyDecides), and only for what its own chat was given.

import (
	"context"
	"encoding/json"
	"fmt"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/deputy"
)

// Curate is what the two tools hand on to.
type Curate interface {
	Decide(ctx context.Context, chat int64, note, verdict string) (string, error)
	SubmitPages(ctx context.Context, chat int64, answer string) (string, error)
}

func init() {
	for name, d := range map[string]def{
		contract.CurateNoteTool: {"Decide one memory note given in your message, by its id: verify, retire or leave, with one line why. Only a run that curates the memory may call it, and only for the notes it was given.",
			`{"type":"object","properties":{"id":{"type":"string","maxLength":200},"verdict":{"type":"string","enum":["verify","retire","leave"]},"reason":{"type":"string","maxLength":300}},"required":["id","verdict","reason"]}`, (*Server).curateNote},
		contract.SubmitPagesTool: {"Hand in the wiki pages for the batch of notes in your message: answer is the JSON your message asks for, as it is. Only a run that merges the memory may call it, once.",
			`{"type":"object","properties":{"answer":{"type":"string","maxLength":1000000}},"required":["answer"]}`, (*Server).submitPages},
	} {
		Classes[name] = "read"
		defs[name] = d
	}
}

func (s *Server) curating(by deputy.Caller) error {
	if by.Curates == "" || by.OpenEgress || by.ResearchMarked || by.Asked {
		return fmt.Errorf("refused: the memory is curated by runs of their own, which nobody typed into and which read neither the open web nor research")
	}
	if s.Curate == nil {
		return fmt.Errorf("refused: this server does not curate memory")
	}
	return nil
}

func (s *Server) curateNote(ctx context.Context, by deputy.Caller, raw json.RawMessage) (string, error) {
	var in struct {
		ID      string `json:"id"`
		Verdict string `json:"verdict"`
		Reason  string `json:"reason"` // asked so that the run's session shows why; the record holds no more of a run's words
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	if err := s.curating(by); err != nil {
		return "", err
	}
	return s.Curate.Decide(ctx, by.ChatID, in.ID, in.Verdict)
}

func (s *Server) submitPages(ctx context.Context, by deputy.Caller, raw json.RawMessage) (string, error) {
	var in struct {
		Answer string `json:"answer"`
	}
	if err := decode(raw, &in); err != nil {
		return "", err
	}
	if err := s.curating(by); err != nil {
		return "", err
	}
	return s.Curate.SubmitPages(ctx, by.ChatID, in.Answer)
}
