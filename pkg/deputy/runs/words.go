package runs

import (
	"fmt"
	"strings"
)

// Words is the run's state for the owner: one word and why.
func (s State) Words() (state, why string) {
	next, has := s.Next()
	held, isHeld := s.Held()
	yours, isYours := s.Yours()
	switch {
	case s.Paused:
		return "paused", "You paused the deputy-owner here: it starts, moves and answers nothing. Cards in work go on."
	case !s.Live:
		return "stopped", "The project is switched off or archived, so no card starts."
	case s.Stopped != "":
		return "stopped", s.Stopped + ". Press Resume to go on."
	case len(s.Order) == 0 && s.Stage == "":
		return "waiting", "No card is in the order, so none is proposed."
	case len(s.Order) == 0:
		return "waiting", "No card is in the order, so nothing starts by itself."
	case isHeld:
		return "waiting", "For you: " + held.Says() + ". Answer it in the Inbox."
	case isYours && (!has || s.Free <= 0):
		return "waiting", fmt.Sprintf("For you: %s is still blocked after your answer (%s). Move or re-run it on the card page.", yours.Card, strings.TrimSuffix(yours.Title, "."))
	case !has:
		return "waiting", "No card of the order is in the Backlog."
	case s.Proposed:
		return "waiting", "For you: " + next.Key + " is proposed in the Inbox and starts when you press Start."
	case next.Asking:
		return "waiting", "A Decision waits on " + next.Key + "."
	case s.Declined:
		return "waiting", "You did not start " + next.Key + ". It is proposed again when you start a card or change the order."
	case s.Stage == "" && s.Free <= 0:
		return "waiting", "No place is free (the project's Build limit). " + next.Key + " is prepared and proposed when one is."
	case s.Stage == "":
		return "waiting", next.Key + " is next. It is proposed in the Inbox once the deputy-owner has prepared it."
	case s.Free <= 0:
		return "waiting", "No place is free (the project's Build limit). " + next.Key + " starts when one is."
	}
	return "running", next.Key + " starts next."
}
