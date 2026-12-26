package actions

import (
	"context"
	"strings"

	"agent_orchestrator/pkg/contract"
)

// cardActions are the owner's Backlog triage: what the board and the card page let the owner do to a card that waits in a Backlog (its words, its criteria, its priority, its list). A card
// in a stage of the workflow is not edited here (moving one is moves.go), and there is no grade and no decision. A new card is not here either: the file_proposal tool already makes one in any project's Backlog, with its evidence.
// delegatedRole is the role the store's board writes are asked for: the deputy-owner moves a Backlog card only because the owner switched the cards class on (the gateway checks that before it
// runs the action), so the owner's permission is what it carries; the store keeps its own rule (a login that only reads has no role) and the Backlog-only rule.
const delegatedRole = "owner"

func cardActions(s Services) []Action {
	const c = "cards"
	const where = " Only a card waiting in a Backlog (not in a stage, not running, not blocked) and not in the system project; the card keys are the ones list_cards shows."
	return append(closeActions(s, c, where), []Action{
		act(c+"_edit", c, "cards.EditBacklog", "Edit a Backlog card's title, its notes (the body) and its tags. Send only what changes: a field left out stays as it is. What is sent replaces the old: send the notes you want kept (read them with get_card), and every tag the card is to have (an empty list takes all off). The scope is not changed; the criteria have their own actions."+where,
			`{"type":"object","properties":{"card":{"type":"string","description":"the card key, like PARA-3"},"title":{"type":"string","maxLength":200},"body":{"type":"string","description":"the card's notes, markdown"},"tags":{"type":"array","maxItems":40,"items":{"type":"string","maxLength":40},"description":"tag names, like UI or DB; a name the project does not have yet is made"}},"required":["card"]}`,
			func(in struct {
				Card        string
				Title, Body *string
				Tags        *[]string
			}) (Target, runFn) {
				return Target{Kind: KindCard, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					var what []string
					if in.Title != nil {
						what = append(what, "title")
					}
					if in.Body != nil {
						what = append(what, "notes")
					}
					if in.Tags != nil {
						what = append(what, "tags")
					}
					if what == nil {
						return Done{}, contract.Refuse(400, "nothing to edit: send title, body or tags")
					}
					err := s.Cards.EditBacklog(ctx, in.Card, in.Title, in.Body, in.Tags, by)
					return Done{Summary: "edited the " + strings.Join(what, " and ") + " of " + in.Card, Path: "/cards/" + in.Card}, err
				}
			}),
		act(c+"_add_criteria", c, "cards.AddBacklogCriteria", "Give a Backlog card acceptance criteria, in order, all or none. Each is one property that pass or fail can decide. A card with none cannot be started."+where,
			`{"type":"object","properties":{"card":{"type":"string"},"criteria":{"type":"array","minItems":1,"maxItems":40,"items":{"type":"string","maxLength":2000}}},"required":["card","criteria"]}`,
			func(in struct {
				Card     string
				Criteria []string
			}) (Target, runFn) {
				return Target{Kind: KindCard, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					ids, err := s.Cards.AddBacklogCriteria(ctx, in.Card, in.Criteria, by)
					return Done{Summary: "added the criteria " + strings.Join(ids, ", ") + " to " + in.Card, Path: "/cards/" + in.Card}, err
				}
			}),
		act(c+"_edit_criterion", c, "cards.EditBacklogCriterion", "Change the words of one criterion of a Backlog card, by its id (get_card lists them). A changed text counts as not tested."+where,
			`{"type":"object","properties":{"card":{"type":"string"},"id":{"type":"string","description":"like A2"},"text":{"type":"string","maxLength":2000}},"required":["card","id","text"]}`,
			func(in struct{ Card, ID, Text string }) (Target, runFn) {
				return Target{Kind: KindCard, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Cards.EditBacklogCriterion(ctx, in.Card, in.ID, in.Text, by)
					return Done{Summary: "edited criterion " + in.ID + " of " + in.Card, Path: "/cards/" + in.Card}, err
				}
			}),
		act(c+"_delete_criterion", c, "cards.DeleteBacklogCriterion", "Delete one criterion of a Backlog card, by its id (get_card lists them). The card's history keeps its last words."+where,
			`{"type":"object","properties":{"card":{"type":"string"},"id":{"type":"string"}},"required":["card","id"]}`,
			func(in struct{ Card, ID string }) (Target, runFn) {
				return Target{Kind: KindCard, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Cards.DeleteBacklogCriterion(ctx, in.Card, in.ID, by)
					return Done{Summary: "deleted criterion " + in.ID + " of " + in.Card, Path: "/cards/" + in.Card}, err
				}
			}),
		act(c+"_set_priority", c, "cards.SetPriorityBacklog", "Rank a Backlog card: low, normal or high. The Backlog lists higher priority first; this is how it is put in order. When several started cards wait for a free agent slot or stage place, the higher priority goes first and equals go by waiting time. It does not start a card, does not stop a running one, and subtasks do not inherit it."+where,
			`{"type":"object","properties":{"card":{"type":"string"},"priority":{"type":"string","enum":["low","normal","high"]}},"required":["card","priority"]}`,
			func(in struct{ Card, Priority string }) (Target, runFn) {
				return Target{Kind: KindCard, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Cards.SetPriorityBacklog(ctx, in.Card, in.Priority, by)
					return Done{Summary: "set the priority of " + in.Card + " to " + in.Priority, Path: "/cards/" + in.Card}, err
				}
			}),
		stepsAction(s, c, where),
		act(c+"_set_list", c, "cards.SetList", "Move a Backlog card between the Backlog lists: qualified (Qualified) or later (Keep for later). It does not start the card and does not move it into a stage."+where,
			`{"type":"object","properties":{"card":{"type":"string"},"list":{"type":"string","enum":["qualified","later"]}},"required":["card","list"]}`,
			func(in struct{ Card, List string }) (Target, runFn) {
				return Target{Kind: KindCard, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Cards.SetList(ctx, in.Card, in.List, by, delegatedRole)
					return Done{Summary: "moved " + in.Card + " to the Backlog list " + in.List, Path: "/cards/" + in.Card}, err
				}
			}),
	}...)
}

// closeActions close a Backlog card and reopen a closed one (PAR-41).
func closeActions(s Services, c, where string) []Action {
	return []Action{
		act(c+"_close", c, "cards.Close", "Close a Backlog card that is finished elsewhere or no longer wanted: it leaves the board and every count, cannot be started until it is reopened, and never counts as Done. Nothing is deleted. why: elsewhere (done elsewhere), unwanted (no longer wanted) or merged (into the card named by into). Refused while the card has something open in the Inbox, or while a parent waits for it as its subtask."+where,
			`{"type":"object","properties":{"card":{"type":"string"},"why":{"type":"string","enum":["elsewhere","unwanted","merged"]},"into":{"type":"string","description":"only for merged: the key of the card it is merged into"},"note":{"type":"string","maxLength":2000,"description":"optional: what a reader should know, such as where it was done"}},"required":["card","why"]}`,
			func(in struct{ Card, Why, Into, Note string }) (Target, runFn) {
				return Target{Kind: KindCard, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					err := s.Cards.Close(ctx, in.Card, in.Why, in.Into, in.Note, by, delegatedRole)
					return Done{Summary: "closed " + in.Card, Path: "/cards/" + in.Card}, err
				}
			}),
		act(c+"_reopen", c, "cards.Reopen", "Reopen a closed card: it goes back to the Backlog list Keep for later. It does not start it: when a parent waits for it as its subtask, the result says so. list_cards with closed true shows the closed cards."+where,
			`{"type":"object","properties":{"card":{"type":"string"}},"required":["card"]}`,
			func(in struct{ Card string }) (Target, runFn) {
				return Target{Kind: KindCard, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
					parent, err := s.Cards.Reopen(ctx, in.Card, by, delegatedRole)
					summary := "reopened " + in.Card + " into Keep for later"
					if parent != "" {
						summary += ". " + parent + " is waiting for it and nothing starts it by itself: start it (move it into a stage) so that " + parent + " can finish"
					}
					return Done{Summary: summary, Path: "/cards/" + in.Card}, err
				}
			}),
	}
}

func stepsAction(s Services, c, where string) Action {
	return act(c+"_set_steps", c, "cards.SetSteps", "Choose who works on a Backlog card: which of the workflow's steps marked \"Runs: decided per card\" are left out (get the project's workflow: its agent steps with cfg.runs \"per_card\", each with its needed_when words). This replaces the whole choice; off is the node ids left out, an empty list means every step. Leave a step out only when the card clearly does not need it, answer its needed_when in answers (by node id), and say why in reason; in doubt leave it on. The check of the change always stays: a choice that would let a change reach Done unchecked is refused."+where,
		`{"type":"object","properties":{"card":{"type":"string"},"off":{"type":"array","items":{"type":"string"}},"answers":{"type":"object","additionalProperties":{"type":"string"}},"reason":{"type":"string"}},"required":["card","off","reason"]}`,
		func(in struct {
			Card, Reason string
			Off          []string
			Answers      map[string]string
		}) (Target, runFn) {
			return Target{Kind: KindCard, Name: in.Card}, func(ctx context.Context, by contract.ActorID) (Done, error) {
				err := s.Cards.SetSteps(ctx, in.Card, in.Off, in.Answers, in.Reason, by)
				return Done{Summary: "chose who works on " + in.Card, Path: "/cards/" + in.Card}, err
			}
		})
}
