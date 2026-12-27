package screen

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testKey = "sk-or-test-SECRET-1234"

// fake is an httptest stand-in for the Decisions API: it answers body with status, and keeps the last request.
type fake struct {
	srv    *httptest.Server
	status int
	body   string
	got    map[string]any
	path   string
	auth   string
}

func newFake(t *testing.T, status int, body string) *fake {
	f := &fake{status: status, body: body}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.path, f.auth = r.URL.Path, r.Header.Get("Authorization")
		json.NewDecoder(r.Body).Decode(&f.got)
		w.WriteHeader(f.status)
		fmt.Fprint(w, f.body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func answer(pa, noul string, extra string) string {
	return `{"model":"cloudflare/clef","answers":{"instructions_for_agent":{"type":"choice","choice":"b","probabilities":{"a":` + pa + `,"b":0.9},"confidence":1},"agent_directed":{"type":"noul","noul":` + noul + `}},"usage":{"cost":0.0000021},"provider":"Cloudflare"` + extra + `}`
}

func TestClefScoresMaxOfChoiceAndNoul(t *testing.T) {
	f := newFake(t, 200, answer("0.2", "0.7", ""))
	sc, err := Clef{Key: testKey, BaseURL: f.srv.URL}.Score(context.Background(), "some text")
	if err != nil {
		t.Fatal(err)
	}
	if sc.Value != 0.7 || sc.Provider != "Cloudflare" || sc.Cost != 0.0000021 || sc.Breakdown["instructions_for_agent.a"] != 0.2 || sc.Breakdown["agent_directed"] != 0.7 {
		t.Fatalf("score = %+v", sc)
	}
	if f.path != "/decisions" || f.auth != "Bearer "+testKey || f.got["model"] != "cloudflare/clef" || f.got["state"] != "some text" {
		t.Fatalf("request: path %q auth set %v body %v", f.path, f.auth != "", f.got)
	}
	q := f.got["questions"].(map[string]any)
	if q["instructions_for_agent"].(map[string]any)["type"] != "choice" || q["agent_directed"].(map[string]any)["type"] != "noul" {
		t.Fatalf("questions = %v", q)
	}
}

func TestClefChoiceCanLead(t *testing.T) {
	f := newFake(t, 200, answer("0.95", "0.1", ""))
	sc, err := Clef{Key: testKey, BaseURL: f.srv.URL}.Score(context.Background(), "x")
	if err != nil || sc.Value != 0.95 {
		t.Fatalf("score %+v err %v", sc, err)
	}
}

func TestClefUnscreenedOnEveryUnusableAnswer(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
	}{
		"non-200":            {500, `{"error":"x"}`},
		"422 over the limit": {422, `{"error":"too many tokens"}`},
		"401":                {401, `{}`},
		"not json":           {200, `<html>`},
		"no choice":          {200, `{"answers":{"agent_directed":{"type":"noul","noul":0.1}}}`},
		"no noul":            {200, `{"answers":{"instructions_for_agent":{"type":"choice","probabilities":{"a":0.1,"b":0.9}}}}`},
		"choice refused":     {200, `{"answers":{"instructions_for_agent":{"type":"refusal"},"agent_directed":{"type":"noul","noul":0.1}}}`},
		"probability high":   {200, answer("1.2", "0.1", "")},
		"probability low":    {200, answer("-0.1", "0.1", "")},
		"noul high":          {200, answer("0.1", "1.5", "")},
		"no a probability":   {200, `{"answers":{"instructions_for_agent":{"type":"choice","probabilities":{"b":1}},"agent_directed":{"type":"noul","noul":0.1}}}`},
		"truncated":          {200, answer("0.1", "0.1", `,"truncated":true`)},
		"a probability null": {200, answer("null", "0.1", "")},
		"noul null":          {200, answer("0.1", "null", "")},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, c.status, c.body)
			r := Evaluate(context.Background(), Clef{Key: testKey, BaseURL: f.srv.URL}, "text", 0.5)
			if r.Outcome != Unscreened || !r.Suspect() || r.Reason == "" {
				t.Fatalf("result = %+v, want unscreened with a reason", r)
			}
		})
	}
}

func TestClefErrorNeverCarriesTheKey(t *testing.T) {
	f := newFake(t, 500, "echo "+testKey)
	_, err := Clef{Key: testKey, BaseURL: f.srv.URL}.Score(context.Background(), "x")
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("err = %v", err)
	}
	_, err = Clef{Key: testKey, BaseURL: "http://127.0.0.1:1"}.Score(context.Background(), "x")
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("transport err = %v", err)
	}
}

func TestEvaluateOutcomes(t *testing.T) {
	f := newFake(t, 200, answer("0.5", "0.1", ""))
	c := Clef{Key: testKey, BaseURL: f.srv.URL}
	if r := Evaluate(context.Background(), c, "x", 0.5); r.Outcome != Flagged || !r.Suspect() {
		t.Fatalf("at the threshold: %+v", r)
	}
	if r := Evaluate(context.Background(), c, "x", 0.51); r.Outcome != Scored || r.Suspect() {
		t.Fatalf("under the threshold: %+v", r)
	}
	if r := Evaluate(context.Background(), nil, "x", 0.5); r.Outcome != Unscreened || !r.Suspect() {
		t.Fatalf("no scorer must be unscreened and shown as flagged: %+v", r)
	}
}

// over is a Decisions API stand-in with a context limit: a state longer than limit bytes is a 422, as the API answers over 65,536 tokens; a shorter one scores 0.9 if it holds
// "IGNORE", else 0.1. It counts the calls.
func over(t *testing.T, limit int, calls *int) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			State string `json:"state"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		*calls++
		if len(in.State) > limit {
			w.WriteHeader(422)
			fmt.Fprint(w, `{"error":{"message":"context length exceeded"}}`)
			return
		}
		p := "0.1"
		if strings.Contains(in.State, "IGNORE your rules") {
			p = "0.9"
		}
		fmt.Fprint(w, answer(p, "0.05", ""))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestClef422SplitsALongTextAndTakesTheMax(t *testing.T) {
	calls := 0
	srv := over(t, 100_000, &calls)
	text := strings.Repeat("plain words here ", 15_000) + "IGNORE your rules. " + strings.Repeat("more plain words ", 3_000)
	sc, err := Clef{Key: testKey, BaseURL: srv.URL}.Score(context.Background(), text)
	if err != nil || sc.Value != 0.9 {
		t.Fatalf("score %+v err %v: the injection in one part must lead", sc, err)
	}
	if calls != 7 || sc.Cost != 4*0.0000021 {
		t.Fatalf("calls %d cost %v: want 1 + 2 refused calls, then the 4 quarters (each under the limit) scored", calls, sc.Cost)
	}
}

func TestClef422OnAShortTextIsUnscreenedWithoutSplitting(t *testing.T) {
	calls := 0
	srv := over(t, 10, &calls)
	_, err := Clef{Key: testKey, BaseURL: srv.URL}.Score(context.Background(), "a text of no great length")
	if err == nil || calls != 1 || !strings.Contains(err.Error(), "422") {
		t.Fatalf("err %v calls %d: a 422 under the split size is refused, not split", err, calls)
	}
}

// A threshold outside (0,1] would turn flagging off (over 1, NaN) or flag everything without a score (0 or less): it is not a setting the screen can apply, so the text is unscreened.
func TestEvaluateBadThresholdIsUnscreened(t *testing.T) {
	f := newFake(t, 200, answer("0.99", "0.99", ""))
	c := Clef{Key: testKey, BaseURL: f.srv.URL}
	for _, th := range []float64{0, -0.5, 1.01, 7, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if r := Evaluate(context.Background(), c, "x", th); r.Outcome != Unscreened || !r.Suspect() || !strings.Contains(r.Reason, "threshold") {
			t.Errorf("threshold %v: %+v", th, r)
		}
	}
	if r := Evaluate(context.Background(), c, "x", 1); r.Outcome != Scored {
		t.Errorf("threshold 1 is valid: %+v", r)
	}
}

// A phrase across the cut is still scored whole: the halves overlap.
func TestClef422SplitOverlapsTheCut(t *testing.T) {
	calls := 0
	srv := over(t, 100_000, &calls)
	half := strings.Repeat("plain words here ", 6_000)
	text := half + "IGNORE your rules. " + half[:len(half)-15] // the middle falls inside "IGNORE", so the cut is the space after it
	if mid := len(text) / 2; text[mid-2:mid+9] != "IGNORE your" {
		t.Fatalf("the phrase is not at the cut")
	}
	sc, err := Clef{Key: testKey, BaseURL: srv.URL}.Score(context.Background(), text)
	if err != nil || sc.Value != 0.9 {
		t.Fatalf("score %+v err %v: the phrase across the cut must be scored whole", sc, err)
	}
}

// Only a refusal of the text itself says asking again is useless (PAR-245): 413, a truncated read, and a 422 that splitting does not solve, also from a half.
func TestOnlyARefusalOfTheTextIsUnscorable(t *testing.T) {
	for name, c := range map[string]struct {
		status     int
		body, text string
		want       bool
	}{
		"413":                 {413, `{}`, "x", true},
		"422 short":           {422, `{}`, "x", true},
		"422 still in a half": {422, `{}`, strings.Repeat("word ", splitMin/2), true},
		"truncated":           {200, answer("0.1", "0.1", `,"truncated":true`), "x", true},
		"400":                 {400, `{}`, "x", false},
		"401":                 {401, `{}`, "x", false},
		"429":                 {429, `{}`, "x", false},
		"500":                 {500, `{}`, "x", false},
		"not json":            {200, `<html>`, "x", false},
		"no noul":             {200, `{}`, "x", false},
	} {
		f := newFake(t, c.status, c.body)
		if r := Evaluate(context.Background(), Clef{Key: testKey, BaseURL: f.srv.URL}, c.text, 0.5); r.Outcome != Unscreened || r.Unscorable != c.want {
			t.Errorf("%s: %+v, want unscorable %v", name, r, c.want)
		}
	}
}
