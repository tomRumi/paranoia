package runs

import (
	"fmt"
	"strings"
)

// Words is the run's state for the owner: one word and why. An open question is said beside what else holds, because it holds only its own card.
func (s State) Words() (state, why string) {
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
	}
	next, has := s.Next()
	asked, isAsked := s.Asked()
	yours, isYours := s.Yours()
	if !has {
		passed := s.passedWords()
		var first string
		switch {
		case isAsked:
			first = "For you: " + asked.Says() + ". Answer it in the Inbox."
		case isYours:
			first = stillBlocked(yours)
		case passed == "":
			return "waiting", "No card of the order is in the Backlog."
		}
		return "waiting", strings.TrimSpace(first + " " + passed)
	}
	if isYours && s.Free <= 0 && !isAsked {
		return "waiting", stillBlocked(yours)
	}
	switch {
	case s.Proposed:
		state, why = "waiting", "For you: "+next.Key+" is proposed in the Inbox and starts when you press Start."
	case s.Declined:
		state, why = "waiting", "You did not start "+next.Key+". It is proposed again when you start a card or change the order."
	case s.Stage == "" && s.Free <= 0:
		state, why = "waiting", "No place is free (the project's Build limit). "+next.Key+" is prepared and proposed when one is."
	case s.Stage == "":
		state, why = "waiting", next.Key+" is next. It is proposed in the Inbox once the deputy-owner has prepared it."
	case s.Free <= 0:
		state, why = "waiting", "No place is free (the project's Build limit). "+next.Key+" starts when one is."
	default:
		state, why = "running", next.Key+" starts next."
	}
	switch {
	case !isAsked:
	case strings.HasPrefix(why, "For you"):
		why += " Also for you: " + asked.Says() + ". Answer it in the Inbox."
	default:
		why += " For you: " + asked.Says() + ". Answer it in the Inbox."
	}
	return state, why
}

func stillBlocked(a Ask) string {
	return fmt.Sprintf("For you: %s is still blocked after your answer (%s). Move or re-run it on the card page.", a.Card, strings.TrimSuffix(a.Title, "."))
}

// passedWords says why the cards of the Backlog that no open question names cannot start, "" when there are none.
func (s State) passedWords() string {
	var waits, decisions []string
	others := false // a card of the Backlog that is passed over for something else than a wait
	for _, c := range s.Order {
		others = others || c.State == "idle" && len(c.Waits) == 0
		switch {
		case c.State != "idle" || s.asked(c.Key):
		case len(c.Waits) > 0:
			waits = append(waits, c.Key+" after "+strings.Join(c.Waits, " and "))
		case s.passed(c):
			decisions = append(decisions, "A Decision waits on "+c.Key+".")
		}
	}
	if len(waits) > 0 {
		lead := "Every card left in the Backlog waits: "
		if others {
			lead = "Waiting: "
		}
		decisions = append([]string{lead + strings.Join(waits, ", ") + "."}, decisions...)
	}
	return strings.Join(decisions, " ")
}
