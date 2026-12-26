package actions

import (
	"context"
	"strings"

	"agent_orchestrator/pkg/contract"
)

// ClassMoves is the class of the card moves. It has no switch of its own: who may move what is set per project in the workflow, and the engine holds every move to it. After web research
// the moves wait for Do it like every class that is not free after research.
const ClassMoves = "moves"

func moveActions(s Services) []Action {
	const where = " The workflow's Who may move what table for the role deputy-owner decides whether this move is allowed; it never passes or skips a gate, never ends a card and never touches the system project. " +
		"Say why in reason: it stands in the card's history and the owner is told."
	const oneStep = `{"type":"object","properties":{"card":{"type":"string","description":"the card key, like PARA-3"},"reason":{"type":"string","maxLength":1000}},"required":["card","reason"]}`
	// one makes a move that takes only the card and why
	one := func(name, calls, desc, did string, do func(ctx context.Context, by contract.ActorID, card, reason string) (string, error)) Action {
		return act(ClassMoves+"_"+name, ClassMoves, calls, desc+where, oneStep, func(in struct{ Card, Reason string }) (Target, runFn) {
			return Target{Kind: KindMove, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
				reason, err := reasonOf(in.Reason)
				if err != nil {
					return Done{}, err
				}
				out, err := do(ctx, by, in.Card, reason)
				return Done{Summary: did + " " + in.Card + " (" + out + "): " + reason, Path: "/cards/" + in.Card}, err
			}
		})
	}
	return []Action{
		act(ClassMoves+"_move", ClassMoves, "moves.Move", "Start a Backlog card (its first stage, or a later one the table allows) or move a card back to an earlier stage or to the Backlog. stage is a stage key as list_cards shows it."+where,
			`{"type":"object","properties":{"card":{"type":"string","description":"the card key, like PARA-3"},"stage":{"type":"string","description":"the stage key to move to, or backlog"},"reason":{"type":"string","maxLength":1000}},"required":["card","stage","reason"]}`,
			func(in struct{ Card, Stage, Reason string }) (Target, runFn) {
				return Target{Kind: KindMove, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					reason, err := reasonOf(in.Reason)
					if err != nil {
						return Done{}, err
					}
					out, err := s.Moves.Move(ctx, by, in.Card, in.Stage, reason)
					return Done{Summary: "moved " + in.Card + " (" + out + "): " + reason, Path: "/cards/" + in.Card}, err
				}
			}),
		act("projects_set_order", "projects", "orders.SaveOrderOf", "Set the order in which the deputy-owner starts a project's cards: every card of the order, first to last (an empty list takes the order away). Only when the owner asks for it in this chat.",
			`{"type":"object","properties":{"project":{"type":"string"},"cards":{"type":"array","maxItems":200,"items":{"type":"string"}}},"required":["project","cards"]}`,
			func(in struct {
				Project string
				Cards   []string
			}) (Target, runFn) {
				return Target{Kind: KindProject, Project: in.Project}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					if !contract.OwnerAsked(ctx) {
						return Done{}, contract.Refuse(403, "refused: the order is the owner's. It is set only when the owner asks for it in a chat")
					}
					err := s.Orders.SaveOrderOf(ctx, in.Project, in.Cards, by)
					return Done{Summary: "set the order of project " + in.Project + ": " + strings.Join(in.Cards, ", "), Path: "/projects/" + in.Project}, err
				}
			}),
		act("projects_set_wait", "projects", "orders.SetWaitOf", "Let a card come after another one: the card is not started until every card it comes after is Done. remove true takes that away. Only when the owner asks for it in this chat.",
			`{"type":"object","properties":{"project":{"type":"string"},"card":{"type":"string"},"after":{"type":"string"},"remove":{"type":"boolean"}},"required":["project","card","after"]}`,
			func(in struct {
				Project, Card, After string
				Remove               bool
			}) (Target, runFn) {
				return Target{Kind: KindProject, Project: in.Project}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					if !contract.OwnerAsked(ctx) {
						return Done{}, contract.Refuse(403, "refused: what a card comes after is the owner's. It is set only when the owner asks for it in a chat")
					}
					err := s.Orders.SetWaitOf(ctx, in.Project, in.Card, in.After, in.Remove, by)
					word := "comes after"
					if in.Remove {
						word = "no longer comes after"
					}
					return Done{Summary: in.Card + " " + word + " " + in.After, Path: "/projects/" + in.Project}, err
				}
			}),
		one("block", "moves.Block", "Block a card.", "blocked", s.moveBlock),
		one("unblock", "moves.Unblock", "Unblock a Blocked card: back to the stage it was blocked in.", "unblocked", s.moveUnblock),
		one("rerun", "moves.Rerun", "Re-run the step a Blocked card stopped at.", "re-ran a step of", s.moveRerun),
	}
}

func (s Services) moveBlock(ctx context.Context, by contract.ActorID, card, reason string) (string, error) {
	return s.Moves.Block(ctx, by, card, reason)
}

func (s Services) moveUnblock(ctx context.Context, by contract.ActorID, card, reason string) (string, error) {
	return s.Moves.Unblock(ctx, by, card, reason)
}

func (s Services) moveRerun(ctx context.Context, by contract.ActorID, card, reason string) (string, error) {
	return s.Moves.Rerun(ctx, by, card, reason)
}

func reasonOf(reason string) (string, error) {
	if reason = strings.TrimSpace(reason); reason == "" {
		return "", contract.Refuse(400, "a reason is required to move or re-run a card")
	}
	return reason, nil
}
