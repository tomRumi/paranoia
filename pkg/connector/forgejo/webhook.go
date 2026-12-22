// Package forgejo is the product's receiving end of a Forgejo webhook (LLD 4.2). A delivery is verified first: X-Forgejo-Signature is the hex HMAC-SHA256 of the raw body with
// the hook's shared secret (services/webhook/shared/payloader.go AddDefaultHeaders, Forgejo v15.0), compared in constant time; then it is read into a small Event.
//
// An event is a wake-up, not evidence: on one the product asks the project's code connector (pkg/connector code.go), whose ci_status and merge read Forgejo itself. So a replayed
// delivery causes at most one more look, and the merge gate never rests on what a delivery says.
package forgejo

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Event is what the product reads of a delivery.
type Event struct {
	Kind     string // push, pull_request or action_run (the X-Forgejo-Event values action_run_success, action_run_failure, action_run_recover)
	Delivery string // X-Forgejo-Delivery, the delivery's id
	Repo     string // owner/name
	Branch   string // push: the branch pushed; pull_request: the request's head branch; action_run: the run's ref
	SHA      string // push: the branch's commit after the push; pull_request: the head commit; action_run: the run's commit
	PR       int64  // pull_request: the request's number
	Action   string // pull_request: opened, synchronized, closed, reopened, ...; action_run: success, failure or recover
	Merged   bool   // pull_request: the request is merged
	URL      string // the request's or the run's page
	Workflow string // action_run: the workflow file
	Status   string // action_run: the run's status (models/actions/status.go)
}

// MaxBody is the largest delivery read: Forgejo's payloads carry a few objects and at most a handful of commits (tens of KiB); a body is read whole before it can be verified, so
// what a caller without the secret can make the product read is bounded.
const MaxBody = 1 << 20

// Verify says whether sig (X-Forgejo-Signature) is the HMAC-SHA256 of body under secret. An empty secret verifies nothing: a hook without one is never trusted.
func Verify(secret, body []byte, sig string) bool {
	if len(secret) == 0 {
		return false
	}
	got, err := hex.DecodeString(strings.TrimSpace(sig))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

type repoJSON struct {
	FullName string `json:"full_name"`
}

type payload struct {
	Ref    string   `json:"ref"`
	After  string   `json:"after"`
	Action string   `json:"action"`
	Repo   repoJSON `json:"repository"`
	PR     *struct {
		Number  int64  `json:"number"`
		HTMLURL string `json:"html_url"`
		Merged  bool   `json:"merged"`
		Head    struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"pull_request"`
	Run *struct {
		WorkflowID string   `json:"workflow_id"`
		CommitSHA  string   `json:"commit_sha"`
		Status     string   `json:"status"`
		HTMLURL    string   `json:"html_url"`
		Ref        string   `json:"prettyref"`
		Repo       repoJSON `json:"repository"`
	} `json:"run"`
}

// Parse reads a verified delivery of the event named by X-Forgejo-Event. ok is false for an event the product does not read.
func Parse(event string, body []byte) (ev Event, ok bool, err error) {
	var p payload
	switch {
	case event == "push", event == "pull_request", strings.HasPrefix(event, "action_run_"):
	default:
		return Event{}, false, nil
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return Event{}, false, fmt.Errorf("the %s delivery is not the JSON Forgejo sends: %v", event, err)
	}
	ev = Event{Kind: event, Repo: p.Repo.FullName, Action: p.Action}
	switch {
	case event == "push":
		ev.Branch, ev.SHA = strings.TrimPrefix(p.Ref, "refs/heads/"), p.After
	case event == "pull_request":
		if p.PR == nil {
			return Event{}, false, errors.New("the pull_request delivery has no pull_request")
		}
		ev.PR, ev.URL, ev.Merged, ev.Branch, ev.SHA = p.PR.Number, p.PR.HTMLURL, p.PR.Merged, p.PR.Head.Ref, p.PR.Head.SHA
	default:
		if p.Run == nil {
			return Event{}, false, fmt.Errorf("the %s delivery has no run", event)
		}
		ev.Kind, ev.Workflow, ev.SHA, ev.Status, ev.URL, ev.Branch = "action_run", p.Run.WorkflowID, p.Run.CommitSHA, p.Run.Status, p.Run.HTMLURL, p.Run.Ref
		if ev.Repo == "" {
			ev.Repo = p.Run.Repo.FullName
		}
	}
	return ev, true, nil
}

// Handler receives deliveries: POST only; the body is verified against secret (asked per delivery, so a rotated secret holds at once) before anything is read from it; on is
// called with each event the product reads. Answers: 401 not verified, 400 not readable, 204 verified but not an event the product reads, 500 on failed, 200 handled.
func Handler(secret func(context.Context) ([]byte, error), on func(context.Context, Event) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
		if err != nil {
			http.Error(w, "the delivery cannot be read", http.StatusRequestEntityTooLarge)
			return
		}
		key, err := secret(r.Context())
		if err != nil {
			http.Error(w, "the hook's secret cannot be read", http.StatusServiceUnavailable)
			return
		}
		if !Verify(key, body, r.Header.Get("X-Forgejo-Signature")) {
			http.Error(w, "the signature does not verify", http.StatusUnauthorized)
			return
		}
		ev, ok, err := Parse(r.Header.Get("X-Forgejo-Event"), body)
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		case !ok:
			w.WriteHeader(http.StatusNoContent)
			return
		}
		ev.Delivery = r.Header.Get("X-Forgejo-Delivery")
		if err := on(r.Context(), ev); err != nil {
			http.Error(w, "the event was not handled: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}
