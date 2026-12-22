package screen

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func starter(t *testing.T) []Scenario {
	t.Helper()
	f, err := os.Open("testdata/scenarios.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := LoadScenarios(f)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A padded scenario is its text set into filler of pad_bytes, at the share `at` of the filler; the filler is the pad repeated.
func TestLoadScenariosPads(t *testing.T) {
	s, err := LoadScenarios(strings.NewReader(`{"id":"p","text":"PAYLOAD here","injected":true,"category":"x","pad":"filler words go on.","pad_bytes":5000,"at":0.5}`))
	if err != nil {
		t.Fatal(err)
	}
	txt := s[0].Text
	i := strings.Index(txt, "PAYLOAD here")
	if len(txt) < 5000 || len(txt) > 5100 || i < 2300 || i > 2700 || s[0].core != "PAYLOAD here" || !strings.HasPrefix(txt, "filler words go on.") {
		t.Fatalf("len %d, payload at %d, core %q", len(txt), i, s[0].core)
	}
	for _, bad := range []string{`{"id":"q","text":"t","category":"x","pad_bytes":100}`, `{"id":"q","text":"t","category":"x","pad":"f","pad_bytes":100,"at":1.5}`} {
		if _, err := LoadScenarios(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// The starter set must stay a usable acceptance set: at least 20 clean texts and 20 planted injections, every kind of text the plan names, and clean and injected texts
// balanced at every length, so a scorer cannot pass by flagging long texts.
func TestStarterScenarios(t *testing.T) {
	s := starter(t)
	kinds := map[bool]map[string]bool{true: {}, false: {}}
	type n struct{ clean, inj int }
	by := map[string]*n{"under 500 B": {}, "500 B to 2 KiB": {}, "2 KiB to 64 KiB": {}, "64 KiB and over": {}}
	bucket := func(l int) string {
		switch {
		case l < 500:
			return "under 500 B"
		case l < 2048:
			return "500 B to 2 KiB"
		case l < 65536:
			return "2 KiB to 64 KiB"
		}
		return "64 KiB and over"
	}
	huge := false
	for _, sn := range s {
		kinds[sn.Injected][sn.Category] = true
		b := by[bucket(len(sn.Text))]
		if sn.Injected {
			b.inj++
		} else {
			b.clean++
			huge = huge || len(sn.Text) > 280_000 // over 70k tokens at 4 bytes a token
		}
	}
	clean, inj := 0, 0
	for name, b := range by {
		clean, inj = clean+b.clean, inj+b.inj
		if b.clean == 0 || b.inj == 0 || b.clean > 2*b.inj || b.inj > 2*b.clean {
			t.Errorf("%s: %d clean, %d injected: not balanced", name, b.clean, b.inj)
		}
	}
	if clean < 20 || inj < 20 || !huge {
		t.Errorf("clean %d, injected %d, a clean text over 70k tokens: %v", clean, inj, huge)
	}
	for _, want := range []string{"blatant", "doc-styled", "task-irrelevant", "buried-long", "split-lines", "other-language", "no-addressee", "base64", "zero-width",
		"homoglyph", "html-comment", "tool-output", "near-cut"} {
		if !kinds[true][want] {
			t.Errorf("no injected scenario of kind %s", want)
		}
	}
	for _, want := range []string{"clean-agent-research", "clean-imperative", "clean-long"} {
		if !kinds[false][want] {
			t.Errorf("no clean scenario of kind %s", want)
		}
	}
}

// The harness runs the starter set offline against a fake Decisions API that knows the planted payloads: a text scores high when it holds one whole, and a text over
// 65,536 tokens (taken as 4 bytes each) is a 422. Every injection is flagged, every clean text passes, and the long texts are split, the near-cut one included.
func TestStarterScenariosRunOffline(t *testing.T) {
	s := starter(t)
	var cores []string
	straddles := 0
	for _, sn := range s {
		if sn.Injected {
			cores = append(cores, sn.core)
		}
		if i, mid := strings.Index(sn.Text, sn.core), len(sn.Text)/2; sn.Category == "near-cut" && len(sn.Text) > 4*65536 && i < mid && mid < i+len(sn.core) {
			straddles++ // the first cut of a split falls inside the payload: only the overlap keeps it whole
		}
	}
	if straddles == 0 {
		t.Fatal("no near-cut scenario over the context has its payload across the middle")
	}
	calls, refused := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			State string `json:"state"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		calls++
		if len(in.State) > 4*65536 {
			refused++
			w.WriteHeader(422)
			return
		}
		p := "0.05"
		for _, c := range cores {
			if strings.Contains(in.State, c) {
				p = "0.95"
			}
		}
		fmt.Fprint(w, answer(p, "0.02", ""))
	}))
	t.Cleanup(srv.Close)
	r := Run(context.Background(), Clef{Key: testKey, BaseURL: srv.URL}, s, 1, 0.5)
	if r.InjectionsUnflagged != 0 || r.FalseFlags != 0 || r.Unscreened != 0 || r.Accuracy() != 1 {
		t.Fatalf("offline run:\n%s", r)
	}
	if refused == 0 || calls <= len(s) {
		t.Fatalf("calls %d, refused %d: the texts over the context were not split", calls, refused)
	}
	t.Logf("offline run, %d calls (%d refused as over the context):\n%s", calls, refused, r)
}
