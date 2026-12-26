package store

// "Who works on this card" (PAR-56): the one write of a card's choice of steps, for the owner's form and the deputy-owner's action alike.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/graph"
)

// maxWhy is the longest reason or answer, in characters.
const maxWhy = 2000

// SetSteps replaces the card's whole choice: off are the step ids left out, answers holds the answer to each one's "needed when" words. Only a card waiting in the Backlog.
func (s *Cards) SetSteps(ctx context.Context, key string, off []string, answers map[string]string, reason string, by contract.ActorID) error {
	if reason = strings.TrimSpace(reason); reason == "" {
		return ErrInput("Say why: a choice of who works on a card needs a reason.")
	}
	for _, text := range append(slices.Collect(maps.Values(answers)), reason) {
		if utf8.RuneCountInString(text) > maxWhy {
			return ErrInput(fmt.Sprintf("Keep the reason and each answer to %d characters or fewer.", maxWhy))
		}
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	id, project, err := s.cardID(ctx, tx, key)
	if err != nil {
		return err
	}
	if err := inBacklog(ctx, tx, id, key); err != nil {
		return err
	}
	var closed bool
	if err := tx.QueryRow(ctx, `SELECT backlog_list='closed' FROM ao.cards WHERE id=$1`, id).Scan(&closed); err != nil {
		return err
	}
	if closed {
		return contract.Refuse(409, "%s is closed. Reopen it first.", key)
	}
	var version int64
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT v.id, v.graph FROM ao.projects p JOIN ao.workflows w ON w.id=p.workflow_id JOIN ao.workflow_versions v ON v.id=w.current_version_id WHERE p.id=$1`, project).Scan(&version, &raw)
	if err != nil {
		return err
	}
	g, err := graph.Parse(raw)
	if err != nil {
		return err
	}
	c := graph.Choice{Off: []string{}, When: map[string]string{}, Answers: map[string]string{}, Reason: reason, By: int64(by), At: time.Now().UTC().Format(time.RFC3339)}
	var names []string
	for _, step := range off {
		n := g.Node(step)
		if n == nil || n.Type != graph.Agent || n.Cfg.Runs != graph.PerCard {
			return ErrInput("The workflow has no step " + step + " that is decided per card.")
		}
		if slices.Contains(c.Off, step) {
			continue
		}
		if when := n.Cfg.NeededWhen; when != "" {
			answer := strings.TrimSpace(answers[step])
			if answer == "" {
				return ErrInput(n.Cfg.Name + " is needed when: " + when + " Say in your answer why that is not so for this card.")
			}
			c.When[step], c.Answers[step] = when, answer
		}
		c.Off = append(c.Off, step)
		names = append(names, n.Cfg.Name)
	}
	if why := g.ChoiceProblem(c.Off); why != "" {
		return ErrInput(why)
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE ao.cards SET step_choice=$2, updated_at=now() WHERE id=$1`, id, b); err != nil {
		return err
	}
	summary := "who works on it: every step"
	if len(names) > 0 {
		summary = "who works on it: without " + strings.Join(names, ", ")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary) VALUES ($1,'card','card.steps',$2,$3,$4)`, int64(by), project, id, summary+". Why: "+reason); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
