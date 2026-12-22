package actions

import (
	"context"

	"agent_orchestrator/pkg/contract"
)

// cardActions are the owner's Backlog triage: what the board and the card page let the owner do to a card that waits in a Backlog (its words, its priority, its list). A card in a stage of
// the workflow, and every decision on one, are not here. A new card is not here either: the file_proposal tool already makes one in any project's Backlog, with its evidence.
// delegatedRole is the role the store's board writes are asked for: the deputy-owner moves a Backlog card only because the owner switched the cards class on (the gateway checks that before it
// runs the action), so the owner's permission is what it carries; the store keeps its own rule (a login that only reads has no role) and the Backlog-only rule.
const delegatedRole = "owner"

func cardActions(s Services) []Action {
	const c = "cards"
	const where = " Only a card waiting in a Backlog (not in a stage, not running, not blocked) and not in the system project; the card keys are the ones list_cards shows."
	return []Action{
		act(c+"_edit", c, "cards.EditBacklog", "Edit a Backlog card's title and its notes (the body). Both are replaced: send the notes you want kept (read them with get_card). The scope and the criteria are not changed."+where,
			`{"type":"object","properties":{"card":{"type":"string","description":"the card key, like PARA-3"},"title":{"type":"string","maxLength":200},"body":{"type":"string","description":"the card's notes, markdown"}},"required":["card","title","body"]}`,
			func(in struct{ Card, Title, Body string }) (Target, runFn) {
				return Target{Kind: KindCard, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Cards.EditBacklog(ctx, in.Card, in.Title, in.Body, by)
					return Done{Summary: "edited the title and notes of " + in.Card, Path: "/cards/" + in.Card}, err
				}
			}),
		act(c+"_set_priority", c, "cards.SetPriorityBacklog", "Rank a Backlog card: low, normal or high. The board and the workflow take higher priority first; this is how the Backlog is put in order."+where,
			`{"type":"object","properties":{"card":{"type":"string"},"priority":{"type":"string","enum":["low","normal","high"]}},"required":["card","priority"]}`,
			func(in struct{ Card, Priority string }) (Target, runFn) {
				return Target{Kind: KindCard, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Cards.SetPriorityBacklog(ctx, in.Card, in.Priority, by)
					return Done{Summary: "set the priority of " + in.Card + " to " + in.Priority, Path: "/cards/" + in.Card}, err
				}
			}),
		act(c+"_set_list", c, "cards.SetList", "Move a Backlog card between the Backlog lists: qualified (Qualified) or later (Keep for later). It does not start the card and does not move it into a stage."+where,
			`{"type":"object","properties":{"card":{"type":"string"},"list":{"type":"string","enum":["qualified","later"]}},"required":["card","list"]}`,
			func(in struct{ Card, List string }) (Target, runFn) {
				return Target{Kind: KindCard, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Cards.SetList(ctx, in.Card, in.List, by, delegatedRole)
					return Done{Summary: "moved " + in.Card + " to the Backlog list " + in.List, Path: "/cards/" + in.Card}, err
				}
			}),
	}
}
