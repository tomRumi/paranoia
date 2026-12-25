package launcher

import (
	"errors"

	"agent_orchestrator/pkg/boximages"
	"agent_orchestrator/pkg/gitsync"
	"agent_orchestrator/pkg/ready"
)

// workProblem turns a failure of the git helper into what the engine acts on: a conflict is a configuration problem that names the files (the card is Blocked INFRA in words, a person settles it,
// Re-run follows); a helper image that is not built is a configuration problem too (missingImage); anything else is an environment problem that comes back by itself. cardless is a chat
// turn or a check: its words speak of no card.
func workProblem(err error, cardless bool) error {
	var ce *gitsync.ConflictError
	if errors.As(err, &ce) {
		return &ready.ProblemError{Problem: ready.Problem{Code: "git_conflict", Class: ready.Configuration, Text: ce.Error()}}
	}
	if pe := missingImage(err); pe != nil {
		var mi *boximages.MissingError
		if cardless && errors.As(err, &mi) {
			pe.Problem.Text = "The image " + mi.Ref + " is not built on this machine (" + mi.Why + "), so this run cannot start. Build it on the Health page, under Box images, then try again."
		}
		return pe
	}
	what := "bring the card's branch"
	if cardless {
		what = "put the source project's files"
	}
	return &ready.ProblemError{Problem: ready.Problem{Code: "git_helper", Class: ready.Environment, Text: "The git helper could not " + what + " to this agent's copy: " + err.Error()}}
}

// missingImage is the finding for a box image that a step needs and this box does not have (a *boximages.MissingError, from the git helper or the skills take-back): it does
// not come back by itself, so the card Blocks, and the words and the card's link send the owner to the Health page's Box images, where Build builds it. nil: err is not that.
func missingImage(err error) *ready.ProblemError {
	var mi *boximages.MissingError
	if !errors.As(err, &mi) {
		return nil
	}
	return &ready.ProblemError{Problem: ready.Problem{Code: "image_missing", Class: ready.Configuration, Fix: &ready.Fix{Href: boximages.Fix, Label: "Open Box images"},
		Text: "The image " + mi.Ref + " is not built on this machine (" + mi.Why + "), so no card of a project with code can run. Build it on the Health page, under Box images, then Re-run."}}
}
