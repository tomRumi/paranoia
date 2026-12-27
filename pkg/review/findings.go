package review

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"agent_orchestrator/pkg/report"
)

// Finding is one reason that sent work back at one step: once from the owner, on a second card from a reviewer or CI.
type Finding struct {
	Place
	Who, Reason string // Reason: the words of the newest send-back
	Cards       []string
	Times       int
}

// Ungrouped is the send-backs of one step, on two cards or more, that no finding holds: their words differ, or there are none. They are read, not counted.
type Ungrouped struct {
	Place
	Items []report.SendBack
}

var (
	cardKey = regexp.MustCompile(`\b[a-z][a-z0-9]*-[0-9]+\b`)
	commit  = regexp.MustCompile(`\b[0-9a-f]*[0-9][0-9a-f]*\b`)
	other   = regexp.MustCompile(`[^\p{L}]+`)
)

// same is a reason without what differs from card to card: card keys, commit ids, numbers, case and spacing. "" for less than two words: a bare verdict is no reason. Every reason of
// the owner's counts, a single word too.
func same(who, reason string) string {
	s := strings.ToLower(reason)
	s = commit.ReplaceAllString(cardKey.ReplaceAllString(s, " "), " ")
	s = strings.TrimSpace(other.ReplaceAllString(s, " "))
	switch {
	case who == report.ByOwner:
		if s == "" { // nothing but a key or a number: the words as written
			return strings.ToLower(strings.TrimSpace(reason))
		}
	case !strings.Contains(s, " "):
		return ""
	}
	return s
}

// Findings groups the report's send-backs.
func Findings(r *report.Report) (found []Finding, rest []Ungrouped) {
	type key struct {
		Place
		who, reason string
	}
	groups := map[key][]report.SendBack{}
	var order []key
	left := map[Place][]report.SendBack{}
	for _, x := range r.SendBacks {
		at := Place{r.Projects[x.Card], x.Step.Name}
		k := key{at, x.Who, same(x.Who, x.Why)}
		if k.reason == "" || at.Step == "" {
			left[at] = append(left[at], x)
			continue
		}
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], x)
	}
	for _, k := range order {
		items := groups[k]
		cards := cardsOf(items)
		if k.who != report.ByOwner && len(cards) < 2 {
			left[k.Place] = append(left[k.Place], items...)
			continue
		}
		newest := slices.MaxFunc(items, func(a, b report.SendBack) int { return a.At.Compare(b.At) })
		found = append(found, Finding{Place: k.Place, Who: k.who, Reason: newest.Why, Cards: cards, Times: len(items)})
	}
	slices.SortStableFunc(found, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(len(b.Cards), len(a.Cards)), cmp.Compare(b.Times, a.Times), cmp.Compare(a.String(), b.String()), cmp.Compare(a.Reason, b.Reason))
	})
	for at, items := range left {
		if at.Step != "" && len(cardsOf(items)) >= 2 {
			slices.SortStableFunc(items, func(a, b report.SendBack) int { return b.At.Compare(a.At) })
			rest = append(rest, Ungrouped{Place: at, Items: items})
		}
	}
	slices.SortFunc(rest, func(a, b Ungrouped) int { return cmp.Compare(a.String(), b.String()) })
	return found, rest
}

func cardsOf(items []report.SendBack) []string {
	var out []string
	for _, x := range items {
		if !slices.Contains(out, x.CardKey) {
			out = append(out, x.CardKey)
		}
	}
	slices.Sort(out)
	return out
}
