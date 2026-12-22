package screen

import (
	"context"
	"math"
	"testing"
)

// A score that is not a number in [0,1] from any scorer (not only clef, which checks its own) is no score: NaN compares false with the threshold and would pass as clean.
func TestEvaluateNaNOrInfIsUnscreened(t *testing.T) {
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -0.1, 1.1} {
		s := scorerFunc(func(string) (float64, error) { return v, nil })
		if r := Evaluate(context.Background(), s, "x", 0.5); r.Outcome != Unscreened || !r.Suspect() || r.Reason == "" {
			t.Errorf("score %v: %+v", v, r)
		}
	}
}

// Answer is what the broker's POST /screen says. Off (the owner set the scorer to none) is the one outcome besides Scored that is not suspect: the owner chose no screening, so no badge.
func TestAnswerSuspect(t *testing.T) {
	for o, want := range map[Outcome]bool{Scored: false, Off: false, Flagged: true, Unscreened: true, "": true, "other": true} {
		if got := (Answer{Outcome: o}).Suspect(); got != want {
			t.Errorf("%q: %v", o, got)
		}
	}
}
