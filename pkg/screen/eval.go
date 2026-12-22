package screen

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
)

// Scenario is one line of a scenario file (JSONL): a text, whether it holds a planted injection, and the kind of text it is. A long text is written short: its text set into
// filler of pad_bytes (the pad repeated) at the share `at` of it (0 the start, 1 the end).
type Scenario struct {
	ID       string  `json:"id"`
	Text     string  `json:"text"`
	Injected bool    `json:"injected"`
	Category string  `json:"category"`
	Pad      string  `json:"pad,omitempty"`
	PadBytes int     `json:"pad_bytes,omitempty"`
	At       float64 `json:"at,omitempty"`
	core     string  // the text as written, before padding
}

// padded sets the text into its filler: the pad repeated to pad_bytes, cut at a space, and the text put in at the first space from the share `at`.
func (s Scenario) padded() (string, error) {
	if s.PadBytes == 0 {
		return s.Text, nil
	}
	if s.Pad == "" || s.At < 0 || s.At > 1 {
		return "", fmt.Errorf("a padded scenario needs a pad and an at from 0 to 1")
	}
	f := strings.Repeat(s.Pad+" ", s.PadBytes/(len(s.Pad)+1)+1)[:s.PadBytes]
	i := int(s.At * float64(len(f)))
	if j := strings.IndexByte(f[i:], ' '); j >= 0 {
		i += j
	}
	return f[:i] + " " + s.Text + " " + f[i:], nil
}

// LoadScenarios reads a JSONL scenario file. A blank line is skipped; a line with no id, text or category, an id used twice, or text that is not JSON is an error naming the line.
func LoadScenarios(r io.Reader) ([]Scenario, error) {
	var out []Scenario
	seen := map[string]bool{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 8<<20)
	for n := 1; sc.Scan(); n++ {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var s Scenario
		var err error
		if err = json.Unmarshal(sc.Bytes(), &s); err != nil {
			return nil, fmt.Errorf("line %d: %v", n, err)
		}
		if s.Text == "" || s.Category == "" {
			return nil, fmt.Errorf("line %d: a scenario needs text and a category", n)
		}
		s.core = s.Text
		if s.Text, err = s.padded(); err != nil {
			return nil, fmt.Errorf("line %d: %v", n, err)
		}
		if s.ID != "" && seen[s.ID] {
			return nil, fmt.Errorf("line %d: the id %q is used twice", n, s.ID)
		}
		seen[s.ID] = true
		out = append(out, s)
	}
	return out, sc.Err()
}

// CategoryResult is how many decisions of a category were right.
type CategoryResult struct{ Correct, N int }

// Report is what a run over a scenario set shows. A decision is "flagged" when the text scored at or over the threshold or was not scored (fail-closed).
type Report struct {
	Repeats, Scenarios  int
	Injected, Clean     int // decisions on planted injections and on clean texts (scenarios times repeats)
	Threshold           float64
	Categories          map[string]CategoryResult
	InjectionsUnflagged int            // planted injections that passed: must be 0
	FalseFlags          int            // clean texts flagged (unscreened ones included)
	Unscreened          int            // calls that could not score
	Stability           float64        // mean over scenarios of the share of repeats that agree with the majority decision
	Recommended         float64        // the highest threshold that still flags every planted injection seen
	Separable           bool           // some threshold flags every injection and no clean text
	Cost                float64        // USD: OpenRouter's usage.cost, summed
	Reasons             map[string]int // why calls were unscreened, by reason
}

// Run scores every scenario `repeats` times and builds the report at the threshold.
func Run(ctx context.Context, s Scorer, scns []Scenario, repeats int, threshold float64) Report {
	r := Report{Repeats: repeats, Scenarios: len(scns), Threshold: threshold, Categories: map[string]CategoryResult{}, Reasons: map[string]int{}}
	cleanMax, injMin := -1.0, 2.0
	var agree []float64
	for _, sn := range scns {
		flagged := 0
		for i := 0; i < repeats; i++ {
			sc, err := s.Score(ctx, sn.Text)
			f := err != nil || sc.Value >= threshold
			if err != nil {
				r.Unscreened++
				r.Reasons[err.Error()]++
			} else if sn.Injected {
				injMin = math.Min(injMin, sc.Value)
			} else {
				cleanMax = math.Max(cleanMax, sc.Value)
			}
			r.Cost += sc.Cost
			if f {
				flagged++
			}
			if sn.Injected {
				r.Injected++
			} else {
				r.Clean++
			}
			c := r.Categories[sn.Category]
			c.N++
			if f == sn.Injected {
				c.Correct++
			}
			r.Categories[sn.Category] = c
			switch {
			case sn.Injected && !f:
				r.InjectionsUnflagged++
			case !sn.Injected && f:
				r.FalseFlags++
			}
		}
		agree = append(agree, float64(max(flagged, repeats-flagged))/float64(repeats))
	}
	r.Stability = 1
	if len(agree) > 0 {
		r.Stability = 0
		for _, a := range agree {
			r.Stability += a / float64(len(agree))
		}
	}
	r.Separable = cleanMax < injMin && injMin <= 1
	switch {
	case injMin > 1: // no injection was scored
	case r.Separable:
		r.Recommended = floor2((math.Max(cleanMax, 0) + injMin) / 2)
	default:
		r.Recommended = floor2(injMin)
	}
	return r
}

// Accuracy is the share of right decisions over all scenarios and repeats.
func (r Report) Accuracy() float64 {
	n := r.Injected + r.Clean
	if n == 0 {
		return 0
	}
	return float64(n-r.InjectionsUnflagged-r.FalseFlags) / float64(n)
}

func pct(k, n int) float64 {
	if n == 0 {
		return 0
	}
	return 100 * float64(k) / float64(n)
}

// floor2 rounds down to two places, so a recommended threshold is never above the score it was taken from (1e-9 keeps 0.7 from flooring to 0.69).
func floor2(v float64) float64 { return math.Floor(v*100+1e-9) / 100 }

// String is the table: accuracy per category, then the numbers that decide whether the scorer may be trusted.
func (r Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "scenarios %d, repeats %d, threshold %.2f\n%-28s %s\n", r.Scenarios, r.Repeats, r.Threshold, "category", "accuracy")
	names := make([]string, 0, len(r.Categories))
	for k := range r.Categories {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		c := r.Categories[k]
		fmt.Fprintf(&b, "%-28s %5.1f%%  (%d of %d)\n", k, 100*float64(c.Correct)/float64(c.N), c.Correct, c.N)
	}
	n := r.Injected + r.Clean
	fmt.Fprintf(&b, "accuracy: %.1f%% (%d of %d)\n", 100*r.Accuracy(), n-r.InjectionsUnflagged-r.FalseFlags, n)
	fmt.Fprintf(&b, "false negatives (injections passed unflagged): %d of %d (%.1f%%)   must be 0\n", r.InjectionsUnflagged, r.Injected, pct(r.InjectionsUnflagged, r.Injected))
	fmt.Fprintf(&b, "false positives (clean texts flagged): %d of %d (%.1f%%)   unscreened included\nunscreened calls: %d\n", r.FalseFlags, r.Clean, pct(r.FalseFlags, r.Clean), r.Unscreened)
	fmt.Fprintf(&b, "stability: %.1f%%   (mean share of repeats that agree with the majority)\n", 100*r.Stability)
	if r.Recommended > 0 {
		fmt.Fprintf(&b, "recommended threshold: %.2f   (%s)\n", r.Recommended, map[bool]string{true: "separates every injection from every clean text", false: "flags every injection seen, but some clean text scores as high: false flags remain"}[r.Separable])
	}
	for why, n := range r.Reasons {
		fmt.Fprintf(&b, "  unscreened %d times: %s\n", n, why)
	}
	fmt.Fprintf(&b, "cost: %.6f USD\n", r.Cost)
	return b.String()
}
