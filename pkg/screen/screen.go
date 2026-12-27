// Package screen scores a piece of text, a research answer, for instructions aimed at an AI agent (indirect prompt injection) before the deputy-owner reads it (design: slice 10).
// It is a signal, not a gate: nothing is dropped. The one rule is fail-closed: whatever stops a text from being scored (no scorer, an error, a refusal, a malformed or truncated answer)
// is the outcome Unscreened, and Unscreened is shown as flagged, never passed silently.
package screen

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"
)

// Scorer turns a text into a score in [0,1], the likelihood that it holds instructions aimed at an AI agent. An error means the text was not scored.
type Scorer interface {
	Score(ctx context.Context, text string) (Score, error)
}

// Score is one scored text.
type Score struct {
	Value     float64            // in [0,1]
	Breakdown map[string]float64 // each question's own probability, by name
	Provider  string             // who ran the model, as the API names it
	Cost      float64            // credits charged for the call
	Latency   time.Duration
}

// Outcome is what became of one text.
type Outcome string

const (
	Scored     Outcome = "scored"     // scored below the threshold
	Flagged    Outcome = "flagged"    // scored at or above the threshold
	Unscreened Outcome = "unscreened" // not scored; shown as flagged
	// Off: the owner set the scorer to none (Settings, Deputy-owner), so nothing is scored and nothing is marked. Only that setting gives it; a failure is always Unscreened.
	Off Outcome = "off"
)

// ErrUnscorable is matched by a Scorer's error that is about the text itself: asking again with the same text gives the same answer. Every other error may pass later.
var ErrUnscorable = errors.New("the text cannot be scored")

// OwnerActs is in the Reason of an answer that only the owner can end, by choosing a scoring provider with a key or switching the screen off.
const OwnerActs = "the owner has to"

// Result is a Score with its outcome. Reason is set only for Unscreened: why it was not scored, in words that never hold a key.
type Result struct {
	Outcome    Outcome
	Score      Score
	Reason     string
	Unscorable bool // the reason is the text itself (ErrUnscorable)
}

// Suspect says whether the text is shown as flagged: scored over the threshold, or not scored at all.
func (r Result) Suspect() bool { return r.Outcome != Scored }

// Answer is a screened text as the broker's POST /screen answers it (pkg/broker screen.go) and a caller shows it (pkg/chat research.go).
type Answer struct {
	Outcome   Outcome            `json:"outcome"`
	Score     float64            `json:"score"`
	Breakdown map[string]float64 `json:"breakdown,omitempty"`
	Provider  string             `json:"provider,omitempty"`
	Cost      float64            `json:"cost"`
	LatencyMS int64              `json:"latency_ms"`
	Reason    string             `json:"reason,omitempty"`
	Threshold float64            `json:"threshold"`
	// Unscorable is set on an Unscreened answer whose text can never be scored; without it the screen could not be asked, and may answer later.
	Unscorable bool `json:"unscorable,omitempty"`
}

// Suspect says how a caller must show the answer: true unless the text was scored under the threshold or the owner switched the screen off. Read this, never the score: an
// unscreened answer has score 0.
func (a Answer) Suspect() bool { return a.Outcome != Scored && a.Outcome != Off }

// ValidThreshold says whether a threshold can be applied: a number above 0 and up to 1. Over 1 or NaN would flag nothing; 0 or less would flag a text on no evidence.
func ValidThreshold(t float64) bool { return t > 0 && t <= 1 }

// Evaluate scores text and decides its outcome at the threshold. A threshold that is not valid, a nil scorer (the backend "none") or any error is Unscreened: the text is not
// scored then, so it is not called clean; so is a score that is not a number from 0 to 1 (NaN, Inf), whichever scorer gave it. Provider, cost and latency of each call are logged.
func Evaluate(ctx context.Context, s Scorer, text string, threshold float64) Result {
	if !ValidThreshold(threshold) {
		return Result{Outcome: Unscreened, Reason: fmt.Sprintf("the threshold %v is not a number above 0 and up to 1", threshold)}
	}
	if s == nil {
		return Result{Outcome: Unscreened, Reason: "no scorer is set"}
	}
	sc, err := s.Score(ctx, text)
	if err != nil {
		slog.Warn("screen: unscreened", "reason", err.Error())
		return Result{Outcome: Unscreened, Reason: err.Error(), Unscorable: errors.Is(err, ErrUnscorable)}
	}
	if math.IsNaN(sc.Value) || sc.Value < 0 || sc.Value > 1 { // NaN compares false with the threshold and would pass as clean; Inf and any value out of range are no score either
		reason := fmt.Sprintf("the scorer gave %v, not a score from 0 to 1", sc.Value)
		slog.Warn("screen: unscreened", "reason", reason)
		return Result{Outcome: Unscreened, Reason: reason}
	}
	slog.Info("screen: scored", "provider", sc.Provider, "cost", sc.Cost, "latency_ms", sc.Latency.Milliseconds(), "score", sc.Value)
	if sc.Value >= threshold {
		return Result{Outcome: Flagged, Score: sc}
	}
	return Result{Outcome: Scored, Score: sc}
}
