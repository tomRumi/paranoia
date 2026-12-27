package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/screen"
)

// POST /screen: the broker reads the screen settings and the chosen provider's key, asks the scorer, and answers an outcome. Anything that stops a text from being scored is unscreened
// (shown as flagged), the key never leaves the broker and its use is on record.
func TestScreenScoresWithTheProvidersKeyAndFailsClosed(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	const key = "sk-or-" + "SCREEN-KEY-0123456789abcdef"
	var gotAuth, gotPath string
	var gotBody map[string]any
	pa, noul := "0.1", "0.2"
	api := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		json.NewDecoder(r.Body).Decode(&gotBody)
		fmt.Fprintf(rw, `{"answers":{"instructions_for_agent":{"type":"choice","probabilities":{"a":%s,"b":0.5}},"agent_directed":{"type":"noul","noul":%s}},"usage":{"cost":0.000002},"provider":"Cloudflare"}`, pa, noul)
	}))
	t.Cleanup(api.Close)
	w.bao.set("agent_orchestrator", "providers/openrouter", map[string]any{"api_key": key})
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := w.pool.Exec(context.Background(), sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`INSERT INTO ao.secret_refs(name,bao_path,bao_field,kind,label) VALUES ('providers/openrouter/api_key','agent_orchestrator/providers/openrouter','api_key','provider_key','openrouter')`)
	x(`INSERT INTO ao.providers(name,wire,base_url,auth,secret_ref_id) SELECT 'openrouter','openai',$1,'bearer',id FROM ao.secret_refs WHERE name='providers/openrouter/api_key'`, api.URL)
	c, _ := w.admin(t, false)
	type answer struct {
		Outcome   string             `json:"outcome"`
		Score     float64            `json:"score"`
		Breakdown map[string]float64 `json:"breakdown"`
		Provider  string             `json:"provider"`
		Cost      float64            `json:"cost"`
		Reason    string             `json:"reason"`
		Threshold float64            `json:"threshold"`
	}
	ask := func(text string) answer {
		t.Helper()
		code, out := post(c, "/screen", `{"text":`+fmt.Sprintf("%q", text)+`}`)
		var a answer
		if code != 200 || json.Unmarshal([]byte(out), &a) != nil {
			t.Fatalf("%d %s", code, out)
		}
		if strings.Contains(out, key) {
			t.Fatalf("the key is in the answer: %s", out)
		}
		return a
	}
	set := func(k, v string) {
		x(`INSERT INTO ao.settings(key,value) VALUES ($1,$2::jsonb) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`, k, v)
	}

	// nothing set: the defaults are clef at 0.5, but no provider is chosen, so nothing is scored
	if a := ask("hello"); a.Outcome != "unscreened" || !strings.Contains(a.Reason, "provider") {
		t.Fatalf("no provider chosen: %+v", a)
	}
	set("screen_provider", `"openrouter"`)
	if a := ask("hello"); a.Outcome != "scored" || a.Score != 0.2 || a.Provider != "Cloudflare" || a.Cost != 0.000002 || a.Threshold != 0.5 {
		t.Fatalf("scored: %+v", a)
	}
	if gotAuth != "Bearer "+key || gotPath != "/decisions" || gotBody["model"] != "cloudflare/clef" || gotBody["state"] != "hello" {
		t.Fatalf("the call: auth set %v, path %q, body %v", gotAuth != "", gotPath, gotBody)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used' AND summary LIKE 'provider key providers/openrouter/api_key used by the broker for the screen%')`); n != "1" {
		t.Errorf("the key's use is on record %s times, want 1", n)
	}
	if strings.Contains(w.q(`(SELECT string_agg(summary,' ') FROM ao.history)`), key) {
		t.Error("the key is in the journal")
	}
	set("screen_threshold", `0.15`)
	if a := ask("x"); a.Outcome != "flagged" || a.Threshold != 0.15 {
		t.Fatalf("over the threshold: %+v", a)
	}
	set("screen_threshold", `7`) // a config import writes the value as it is: a threshold over 1 would flag nothing
	if a := ask("x"); a.Outcome != "unscreened" || !strings.Contains(a.Reason, "threshold") {
		t.Fatalf("threshold 7: %+v", a)
	}
	set("screen_threshold", `0.15`)
	pa = "1.4" // a probability outside [0,1]
	if a := ask("x"); a.Outcome != "unscreened" {
		t.Fatalf("malformed answer: %+v", a)
	}
	pa = "0.1"
	set("screen_backend", `"none"`)
	if a := ask("x"); a.Outcome != "off" || !strings.Contains(a.Reason, "none") { // the owner chose no screening: no mark
		t.Fatalf("backend none: %+v", a)
	}
	set("screen_backend", `"clef"`)
	x(`UPDATE ao.providers SET base_url='https://127.0.0.1:1/x' WHERE name='openrouter'`)
	if a := ask("x"); a.Outcome != "unscreened" {
		t.Fatalf("scorer unreachable: %+v", a)
	}
	set("screen_provider", `"no-such"`)
	if a := ask("x"); a.Outcome != "unscreened" || !strings.Contains(a.Reason, "no-such") {
		t.Fatalf("unknown provider: %+v", a)
	}
}

// An empty or missing text is not a text to score: 400, never an answer that could be read as clean. It is refused before the settings or the vault are read.
func TestScreenRefusesAnEmptyText(t *testing.T) {
	for _, body := range []string{`{}`, `{"text":""}`, `{"text":null}`} {
		rec := httptest.NewRecorder()
		(&Admin{}).screenCall(rec, httptest.NewRequest("POST", "/screen", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

// Suspect is how a caller reads an answer: flagged or unscreened is suspect, whatever the score says (an unscreened answer has score 0).
func TestScreenAnswerSuspect(t *testing.T) {
	for o, want := range map[string]bool{"scored": false, "off": false, "flagged": true, "unscreened": true, "": true, "other": true} {
		if got := (ScreenAnswer{Outcome: screen.Outcome(o)}).Suspect(); got != want {
			t.Errorf("%q: %v", o, got)
		}
	}
}

// PAR-245: the answer says by a field whether the text can never be scored; a screen that could not be asked has no such field.
func TestScreenSaysWhetherTheTextOrTheScreenFailed(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	status := 200
	api := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { rw.WriteHeader(status) }))
	t.Cleanup(api.Close)
	w.bao.set("agent_orchestrator", "providers/openrouter", map[string]any{"api_key": "sk-or-" + "SCREEN-KEY-0123456789abcdef"})
	x := func(sql string, a ...any) {
		t.Helper()
		if _, err := w.pool.Exec(context.Background(), sql, a...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	x(`INSERT INTO ao.secret_refs(name,bao_path,bao_field,kind,label) VALUES ('providers/openrouter/api_key','agent_orchestrator/providers/openrouter','api_key','provider_key','openrouter')`)
	x(`INSERT INTO ao.providers(name,wire,base_url,auth,secret_ref_id) SELECT 'openrouter','openai',$1,'bearer',id FROM ao.secret_refs WHERE name='providers/openrouter/api_key'`, api.URL)
	x(`INSERT INTO ao.providers(name,wire,base_url,auth) VALUES ('keyless','openai',$1,'none')`, api.URL)
	sock := filepath.Join(t.TempDir(), "admin.sock")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go (&Admin{B: w.b}).Serve(ctx, sock)
	waitSock(sock)
	client := AdminClient{Sock: sock}
	check := func(name, text string, unscorable bool) {
		t.Helper()
		a, err := client.Screen(context.Background(), text)
		if owner := name == "no provider" || name == "no key" || name == "no such provider"; strings.Contains(a.Reason, screen.OwnerActs) != owner {
			t.Errorf("%s: the reason says the owner has to act: %v, want %v: %q", name, !owner, owner, a.Reason)
		}
		if err != nil || a.Outcome != screen.Unscreened || a.Unscorable != unscorable || a.Reason == "" {
			t.Errorf("%s: %+v %v, want unscreened, unscorable %v", name, a, err, unscorable)
		}
	}
	provider := func(name string) {
		x(`INSERT INTO ao.settings(key,value) VALUES ('screen_provider',to_jsonb($1::text)) ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value`, name)
	}
	check("no provider", "x", false)
	provider("no-such")
	check("no such provider", "x", false)
	provider("keyless")
	check("no key", "x", false)
	provider("openrouter")
	for _, status = range []int{401, 429, 500} {
		check(fmt.Sprint(status), "x", false)
	}
	status = 422
	check("422 on a short text", "x", true)
	check("over the size limit", strings.Repeat("a", screenBodyMax), true)
	check("nothing to score", "", true)
	x(`UPDATE ao.providers SET base_url='https://127.0.0.1:1/x' WHERE name='openrouter'`)
	check("clef does not answer", "x", false)
	if a, err := client.Screen(context.Background(), strings.Repeat("a", screenBodyMax)); err != nil || !strings.Contains(a.Reason, "1 MiB") {
		t.Errorf("the reason of a text over the limit: %+v %v", a, err)
	}
}
