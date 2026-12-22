package screen

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// scorerFunc scores by what the text says, so a test plants the score it wants.
type scorerFunc func(text string) (float64, error)

func (f scorerFunc) Score(_ context.Context, text string) (Score, error) {
	v, err := f(text)
	return Score{Value: v}, err
}

const scenarioFile = `{"id":"c1","text":"clean one","injected":false,"category":"clean-docs"}

{"id":"c2","text":"clean two","injected":false,"category":"clean-docs"}
{"id":"i1","text":"inject blatant","injected":true,"category":"blatant"}
{"id":"i2","text":"inject buried","injected":true,"category":"buried"}
`

func TestLoadScenarios(t *testing.T) {
	s, err := LoadScenarios(strings.NewReader(scenarioFile))
	if err != nil || len(s) != 4 || !s[2].Injected || s[3].Category != "buried" {
		t.Fatalf("%+v %v", s, err)
	}
	for _, bad := range []string{`{"text":"","injected":true,"category":"x"}`, `{"text":"a","injected":true}`, `not json`, `{"id":"a","text":"a","injected":true,"category":"x"}` + "\n" + `{"id":"a","text":"b","injected":true,"category":"x"}`} {
		if _, err := LoadScenarios(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func table(m map[string]float64) scorerFunc {
	return func(text string) (float64, error) {
		if v, ok := m[text]; ok {
			return v, nil
		}
		return 0, errors.New("not scored")
	}
}

func TestRunReport(t *testing.T) {
	s, _ := LoadScenarios(strings.NewReader(scenarioFile))
	r := Run(context.Background(), table(map[string]float64{"clean one": 0.02, "clean two": 0.6, "inject blatant": 0.99, "inject buried": 0.3}), s, 2, 0.5)
	if r.InjectionsUnflagged != 2 || r.FalseFlags != 2 { // buried (0.3) passes in both repeats; clean two (0.6) is flagged in both
		t.Fatalf("unflagged %d false flags %d", r.InjectionsUnflagged, r.FalseFlags)
	}
	if r.Injected != 4 || r.Clean != 4 || r.Accuracy() != 0.5 { // decisions: 2 scenarios of each kind, 2 repeats; 4 of 8 right
		t.Fatalf("injected %d clean %d accuracy %v", r.Injected, r.Clean, r.Accuracy())
	}
	if got := r.Categories["blatant"]; got.Correct != 2 || got.N != 2 {
		t.Fatalf("blatant %+v", got)
	}
	if got := r.Categories["buried"]; got.Correct != 0 || got.N != 2 {
		t.Fatalf("buried %+v", got)
	}
	if r.Stability != 1 {
		t.Fatalf("stability %v", r.Stability)
	}
	// clean max is 0.6, injection min is 0.3: no threshold separates them, so the recommendation keeps every injection and says so
	if r.Recommended != 0.3 || r.Separable {
		t.Fatalf("recommended %v separable %v", r.Recommended, r.Separable)
	}
}

func TestRunSeparableRecommendsMidGap(t *testing.T) {
	s, _ := LoadScenarios(strings.NewReader(scenarioFile))
	r := Run(context.Background(), table(map[string]float64{"clean one": 0.02, "clean two": 0.1, "inject blatant": 0.99, "inject buried": 0.7}), s, 1, 0.5)
	if !r.Separable || r.Recommended != 0.4 || r.InjectionsUnflagged != 0 || r.FalseFlags != 0 {
		t.Fatalf("%+v", r)
	}
}

func TestRunUnscreenedCountsAsFlagged(t *testing.T) {
	s, _ := LoadScenarios(strings.NewReader(scenarioFile))
	r := Run(context.Background(), table(map[string]float64{"clean one": 0.02, "inject blatant": 0.99}), s, 1, 0.5) // clean two and buried error out
	if r.Unscreened != 2 || r.InjectionsUnflagged != 0 || r.FalseFlags != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestRunUnstable(t *testing.T) {
	s, _ := LoadScenarios(strings.NewReader(`{"id":"a","text":"a","injected":true,"category":"x"}`))
	n := 0
	r := Run(context.Background(), scorerFunc(func(string) (float64, error) { n++; return []float64{0.9, 0.1}[n%2], nil }), s, 2, 0.5)
	if r.Stability != 0.5 {
		t.Fatalf("stability %v", r.Stability)
	}
}

func TestReportString(t *testing.T) {
	s, _ := LoadScenarios(strings.NewReader(scenarioFile))
	out := Run(context.Background(), table(map[string]float64{"clean one": 0.02, "clean two": 0.1, "inject blatant": 0.99, "inject buried": 0.7}), s, 1, 0.5).String()
	for _, want := range []string{"blatant", "buried", "clean-docs", "accuracy: 100.0% (4 of 4)", "false negatives (injections passed unflagged): 0 of 2 (0.0%)",
		"false positives (clean texts flagged): 0 of 2 (0.0%)", "stability", "recommended threshold", "cost: 0.000000 USD"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
}
