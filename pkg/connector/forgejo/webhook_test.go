package forgejo

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// obj is one object captured from the instance's API (../testdata/forgejo): the payloads below are built of them the way Forgejo builds a delivery (modules/structs/hook.go
// PushPayload, PullRequestPayload, ActionPayload), indented as it sends them.
func obj(t *testing.T, name string) map[string]any {
	b, err := os.ReadFile("../testdata/forgejo/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func deliver(t *testing.T, h http.Handler, event string, body []byte, sig string) int {
	r := httptest.NewRequest("POST", "/hook", strings.NewReader(string(body)))
	r.Header.Set("X-Forgejo-Event", event)
	r.Header.Set("X-Forgejo-Delivery", "d-1")
	if sig != "" {
		r.Header.Set("X-Forgejo-Signature", sig)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func TestADeliveryIsVerifiedThenRead(t *testing.T) {
	const secret = "hook-secret"
	var got []Event
	h := Handler(func(context.Context) ([]byte, error) { return []byte(secret), nil }, func(_ context.Context, e Event) error { got = append(got, e); return nil })
	repo, pr := obj(t, "repo"), obj(t, "pull")
	run := obj(t, "runs")["workflow_runs"].([]any)[0].(map[string]any)
	pr["merged"] = true
	payloads := map[string]any{
		"push":               map[string]any{"ref": "refs/heads/card/P1-7", "before": "b0", "after": "c1", "commits": []any{}, "repository": repo},
		"pull_request":       map[string]any{"action": "closed", "number": pr["number"], "pull_request": pr, "repository": repo},
		"action_run_success": map[string]any{"action": "success", "run": run, "prior_status": "running"},
	}
	for _, ev := range []string{"push", "pull_request", "action_run_success"} {
		body, _ := json.MarshalIndent(payloads[ev], "", "  ")
		if c := deliver(t, h, ev, body, sign(secret, body)); c != 200 {
			t.Fatalf("%s: %d", ev, c)
		}
	}
	if len(got) != 3 {
		t.Fatalf("events: %+v", got)
	}
	head := pr["head"].(map[string]any)
	want := []Event{
		{Kind: "push", Delivery: "d-1", Repo: "paranoia/protection-test", Branch: "card/P1-7", SHA: "c1"},
		{Kind: "pull_request", Delivery: "d-1", Repo: "paranoia/protection-test", Branch: head["ref"].(string), SHA: head["sha"].(string), PR: 9, Action: "closed", Merged: true, URL: pr["html_url"].(string)},
		{Kind: "action_run", Delivery: "d-1", Repo: "paranoia/protection-test", Branch: run["prettyref"].(string), SHA: run["commit_sha"].(string), Action: "success", URL: run["html_url"].(string), Workflow: "smoke.yml", Status: "success"},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d:\n got %+v\nwant %+v", i, got[i], want[i])
		}
	}
}

func TestADeliveryThatDoesNotVerifyIsRefusedUnread(t *testing.T) {
	called := 0
	on := func(context.Context, Event) error { called++; return nil }
	h := Handler(func(context.Context) ([]byte, error) { return []byte("hook-secret"), nil }, on)
	body := []byte(`{"ref":"refs/heads/main","after":"c1","repository":{"full_name":"o/r"}}`)
	for name, sig := range map[string]string{
		"no signature":       "",
		"another secret":     sign("other", body),
		"another body":       sign("hook-secret", []byte(`{"ref":"refs/heads/main","after":"c2"}`)),
		"not hex":            "zz" + sign("hook-secret", body)[2:],
		"the sha1 signature": "sha1=" + sign("hook-secret", body),
	} {
		if c := deliver(t, h, "push", body, sig); c != http.StatusUnauthorized {
			t.Errorf("%s: %d", name, c)
		}
	}
	empty := Handler(func(context.Context) ([]byte, error) { return nil, nil }, on) // a hook without a secret is never trusted
	if c := deliver(t, empty, "push", body, sign("", body)); c != http.StatusUnauthorized {
		t.Errorf("no secret configured: %d", c)
	}
	broken := Handler(func(context.Context) ([]byte, error) { return nil, errors.New("vault down") }, on)
	if c := deliver(t, broken, "push", body, sign("hook-secret", body)); c != http.StatusServiceUnavailable {
		t.Errorf("secret not readable: %d", c)
	}
	if called != 0 {
		t.Fatalf("an unverified delivery reached the product %d time(s)", called)
	}
	if c := deliver(t, h, "issues", body, sign("hook-secret", body)); c != http.StatusNoContent || called != 0 {
		t.Errorf("a verified event the product does not read: %d", c)
	}
	if c := deliver(t, h, "push", []byte("not json"), sign("hook-secret", []byte("not json"))); c != http.StatusBadRequest {
		t.Errorf("a verified body that is not JSON: %d", c)
	}
	fails := Handler(func(context.Context) ([]byte, error) { return []byte("hook-secret"), nil }, func(context.Context, Event) error { return errors.New("db down") })
	if c := deliver(t, fails, "push", body, sign("hook-secret", body)); c != http.StatusInternalServerError {
		t.Errorf("the product failed to handle it: %d (Forgejo must see a failed delivery)", c)
	}
	r := httptest.NewRequest("GET", "/hook", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", w.Code)
	}
}
