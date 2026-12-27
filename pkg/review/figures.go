package review

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"agent_orchestrator/pkg/report"
)

const hour = time.Hour

// The figures of the report a proposal can name, per project and step.
const (
	SendBacksPerCard = "send_backs_per_card"
	FailedRuns       = "failed_runs"
	RepeatedRuns     = "repeated_runs"
	TokensPerCard    = "tokens_per_card"
	WaitPerCard      = "wait_per_card"
)

// Figures in the order they are listed, and what each is in words.
var Figures = []string{SendBacksPerCard, FailedRuns, RepeatedRuns, TokensPerCard, WaitPerCard}

var figureWords = map[string]string{SendBacksPerCard: "send-backs per card", FailedRuns: "share of runs that failed", RepeatedRuns: "share of runs that were repeated",
	TokensPerCard: "tokens per card", WaitPerCard: "waiting time per card"}

// FigureWords says what a figure is.
func FigureWords(name string) string { return figureWords[name] }

// Value is a figure as two counts, so that it is never divided by nothing.
type Value struct{ Num, Den float64 }

// Words is the figure with its counts, or "no data".
func (v Value) Words(figure string) string {
	if v.Den <= 0 {
		return "no data"
	}
	switch figure {
	case FailedRuns, RepeatedRuns:
		return fmt.Sprintf("%.0f%% (%s of %s)", 100*v.Num/v.Den, number(v.Num), many(int(v.Den), "run"))
	case TokensPerCard:
		return fmt.Sprintf("%s (%s tokens, %s)", number(v.Num/v.Den), number(v.Num), many(int(v.Den), "card"))
	case WaitPerCard:
		return fmt.Sprintf("%s (%s, %s)", duration(v.Num/v.Den), duration(v.Num), many(int(v.Den), "card"))
	}
	return fmt.Sprintf("%.2f (%s, %s)", v.Num/v.Den, many(int(v.Num), "send-back"), many(int(v.Den), "card"))
}

func number(f float64) string {
	s := strconv.FormatInt(int64(f+0.5), 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func duration(seconds float64) string {
	s := int64(seconds)
	switch {
	case s >= 86400:
		return fmt.Sprintf("%dd %dh", s/86400, s%86400/3600)
	case s >= 3600:
		return fmt.Sprintf("%dh %dm", s/3600, s%3600/60)
	}
	return fmt.Sprintf("%dm", s/60)
}

func many(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return number(float64(n)) + " " + word + "s"
}

// Place is one step of one project; the report's steps of the same name in any workflow count together.
type Place struct{ Project, Step string }

func (p Place) String() string { return p.Project + ", step " + p.Step }

// Places are the steps of the report that had a run or a send-back, by project and name.
func Places(r *report.Report) []Place {
	seen := map[Place]bool{}
	for _, x := range r.Runs {
		if x.InPeriod && x.Card != 0 && x.Step.Name != "" {
			seen[Place{r.Projects[x.Card], x.Step.Name}] = true
		}
	}
	for _, x := range r.SendBacks {
		if x.Step.Name != "" {
			seen[Place{r.Projects[x.Card], x.Step.Name}] = true
		}
	}
	var out []Place
	for p := range seen {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Place) int { return strings.Compare(a.Project+"\x00"+a.Step, b.Project+"\x00"+b.Step) })
	return out
}

// Measure is one figure of one step, from the report's own items.
func Measure(r *report.Report, at Place, figure string) Value {
	var v Value
	cards := map[int64]bool{}
	here := func(card int64, s report.Step) bool {
		return card != 0 && s.Name == at.Step && r.Projects[card] == at.Project
	}
	switch figure {
	case FailedRuns, RepeatedRuns:
		for _, x := range r.Runs {
			if x.InPeriod && here(x.Card, x.Step) {
				v.Den++
				if figure == FailedRuns && x.Failed || figure == RepeatedRuns && x.Repeated {
					v.Num++
				}
			}
		}
		return v
	case SendBacksPerCard:
		for _, x := range r.Runs {
			if x.InPeriod && here(x.Card, x.Step) {
				cards[x.Card] = true
			}
		}
		for _, x := range r.SendBacks {
			if here(x.Card, x.Step) {
				cards[x.Card], v.Num = true, v.Num+1
			}
		}
	case TokensPerCard:
		for _, x := range r.Runs {
			if x.InPeriod && x.Known && here(x.Card, x.Step) {
				cards[x.Card], v.Num = true, v.Num+float64(x.In+x.Out)
			}
		}
	case WaitPerCard:
		for _, x := range r.Slices {
			if x.What != report.NoStep && here(x.Card, x.Step) {
				cards[x.Card] = true
				if x.What != report.Worked {
					v.Num += x.Length().Seconds()
				}
			}
		}
	}
	v.Den = float64(len(cards))
	return v
}
