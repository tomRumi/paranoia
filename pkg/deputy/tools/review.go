package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/review"
	"agent_orchestrator/pkg/store"
)

// reviewing holds a run the weekly review started to proposing: it reads, comments and files with file_proposal. Every other change it could reach is refused, since a lesson is only
// proposed: act's writes (instructions, skills, workflows, memory rules, new cards past file_proposal's checks) and a check run, which could file without evidence cards.
func (s *Server) reviewing(ctx context.Context, by deputy.Caller, name, args string) error {
	if s.DB == nil || name != "act" && name != "start_check" || s.readsOnly(name, args) {
		return nil
	}
	is, err := review.IsReviewRun(ctx, s.DB, by.RunID)
	if err != nil || !is {
		return err
	}
	return fmt.Errorf("refused: this run is the weekly review, which only reads, comments and proposes. It changes no instructions, skills, workflows or memory rules and makes no card but by file_proposal: propose the change there")
}

func (s *Server) proposal(ctx context.Context, by deputy.Caller, args json.RawMessage) (string, error) {
	var in struct {
		Project, Title, Evidence, Change string
		Criteria, Tags, Cards            []string
		Figure                           struct{ Name, Project, Step string }
	}
	if err := decode(args, &in); err != nil {
		return "", err
	}
	if strings.TrimSpace(in.Evidence) == "" || strings.TrimSpace(in.Change) == "" {
		return "", fmt.Errorf("a proposal needs the evidence (what you saw, with its source) and the exact change")
	}
	if err := store.CheckCriteria(in.Criteria); err != nil { // before the write: CreateCard would leave a blank one out, and a refused one files no card
		return "", err
	}
	required, err := review.IsReviewRun(ctx, s.DB, by.RunID)
	if err != nil {
		return "", err
	}
	record, err := review.Check(ctx, s.DB, review.Filing{Project: in.Project, Title: strings.TrimSpace(in.Title), Cards: in.Cards, Figure: in.Figure.Name,
		At: review.Place{Project: in.Figure.Project, Step: in.Figure.Step}, Required: required}, time.Now())
	if err != nil {
		return "", err
	}
	who, err := s.actor(ctx)
	if err != nil {
		return "", err
	}
	key, err := s.Cards.CreateCard(ctx, store.NewCard{Project: in.Project, Title: in.Title, List: "qualified", By: who, Run: by.RunID, Criteria: in.Criteria, Tags: in.Tags, Also: record.Store,
		Body: "Proposed by the deputy-owner. Nothing is applied until the owner takes it.\n\n## Evidence\n\n" + strings.TrimSpace(in.Evidence) + "\n\n## The exact change\n\n" + strings.TrimSpace(in.Change) + record.Text()})
	if err != nil {
		return "", err
	}
	return "Filed " + key + " in the Backlog of " + in.Project + ".", nil
}
