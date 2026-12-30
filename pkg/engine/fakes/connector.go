package fakes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"agent_orchestrator/pkg/contract"
)

// Connector is the fake project connector (design 4.6): restore points and publishes that are remembered by key, so asking twice with one key does the work once.
// With Dir set the memory is files (one per key), so it survives the death of the engine process and a checker outside the engine can count what really happened.
type Connector struct {
	Dir string // "" = in memory

	mu    sync.Mutex
	mem   map[string]int
	calls map[string]int

	// Fault knobs (tests). Each is read at every call.
	Err            func(verb, key string) error // a call that fails (timeout, connection refused, ...)
	Unverified     bool                         // verify answers verified:false
	Unknown        bool                         // effect_check answers unknown
	PublishRefuse  bool                         // publish answers ok:false
	CheckProblems  []string                     // check answers ok:false with these problems
	RestoreRefuse  bool                         // restore answers ok:false: refused, nothing restored
	RestoreDiffers string                       // restore answers ok:false, ran:true with this detail: it was carried out, its own check after it differs
	AnswerLost     func(verb, key string) bool  // the verb is carried out and its answer never arrives (a timeout after the work was done): the call fails
	// Delay makes a verb slow (a real snapshot takes 30 s): the call waits that long, or until its context ends. Limit plays the broker (pkg/connector): a call that would take longer
	// than Limit is cut at Limit with the runner's words; a publish cut so has been done (the work is not undone by the cut), a restore point has not.
	Delay func(verb string) time.Duration
	Limit time.Duration
	// Code makes it a connector of the code profile (pkg/connector code.go): a repository host with this state. nil: the site profile.
	Code *CodeHost
}

// CodeHost is the fake repository host behind a code connector: one merge request per card, its CI, the fence.
type CodeHost struct {
	CI string // the CI of every request's head: pending, success, failure, cancelled or none ("" = success)
	// The branch and the request's head (PAR-57). Every call reads them.
	Folders      []string            // names Compare answers are folders
	Branch       map[string][]string // files a card's branch changed, by card key: Compare finds them beside what the card named
	CompareErr   error               // non-nil: Compare fails with it
	Hand         string              // what HandMerge says was settled by hand
	NotOnlyMerge bool                // HandMerge cannot show that only main was merged
	Moved        string              // "" = the branch is at head-<card>; else the head Update answers with and the request shows
	Pushed       string              // someone pushed this commit to the card's branch after the runs: nobody has seen it
	Stale        string              // non-empty: ci_status shows this commit, not the branch's head (an older commit's CI)
	Conflict     []string            // Update answers a conflict in these files
	Diverged     bool                // Update answers that host and box both moved on
	ConflictCard string              // "" = Conflict is every card's; else this card's only
	Base         string              // the commit of main Update says it merged in; "" = none
	Renamed      [][2]string         // the numbered files Update says it renamed with that merge
	Unnumbered   string              // non-empty: Update cannot give a new numbered file its number, for this reason
	BaseMoves    int                 // the next merges answer base_moved, this many
	FenceCard    string              // only this card's request changes a fence path
	Silent       bool                // the host answers nothing: every verb but manifest fails, and Update too
	Log          string              // ci_log's log
	LogFails     int                 // the next ci_log calls fail with LogError, this many
	LogError     string
	Jobs         []map[string]any // ci_log's failed jobs; nil: the one job ci.yml / quick with Log
	NoWork       bool             // the branch holds nothing beyond main
	updates      int
	Fence        bool   // the requests change a fence path: merge answers needs_owner until OwnerMerged
	OwnerMerged  bool   // the owner has merged the fence requests in the host
	Pending      bool   // merge answers pending: the host has not finished checking whether the request can be merged
	Refuse       string // merge answers refused with these words
	merged       map[string]bool
}

type conflictError []string

func (e conflictError) Error() string           { return "conflict in " + strings.Join(e, ", ") }
func (e conflictError) ConflictFiles() []string { return e }

type divergedError struct{}

func (divergedError) Error() string {
	return "the card branch on the code host and the copy on this box have both moved on"
}
func (divergedError) Diverged() bool { return true }

type unnumberedError string

func (e unnumberedError) Error() string      { return string(e) }
func (e unnumberedError) Unnumbered() string { return string(e) }

func (h *CodeHost) head(card string) string {
	if h.Pushed != "" {
		return h.Pushed
	}
	if h.Moved != "" {
		return h.Moved
	}
	return "head-" + sum(card)
}

// Update is the engine's Branches over the fake host: the site profile has no branch.
func (c *Connector) Update(_ context.Context, _, card string) (head, base string, renamed [][2]string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.Code
	switch {
	case h == nil:
		return "", "", nil, nil
	case h.Silent:
		return "", "", nil, fmt.Errorf("the host did not answer")
	case h.Conflict != nil && (h.ConflictCard == "" || h.ConflictCard == card):
		return "", "", nil, conflictError(h.Conflict)
	case h.Unnumbered != "":
		return "", "", nil, unnumberedError(h.Unnumbered)
	case h.Diverged:
		return "", "", nil, divergedError{}
	case h.NoWork:
		return "", "", nil, nil
	}
	h.updates++
	return h.head(card), h.Base, h.Renamed, nil
}

func (c *Connector) Head(_ context.Context, _, card string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.Code
	if h == nil || h.NoWork {
		return "", nil
	}
	if h.Silent {
		return "", fmt.Errorf("the host did not answer")
	}
	return h.head(card), nil
}

// Unseen is one commit, the head, when a run was given another one. The head Update moved to (Moved) is a clean merge of main: not counted.
func (c *Connector) Unseen(_ context.Context, _, head, seen string) ([]contract.Commit, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if head == seen || (c.Code != nil && head == c.Code.Moved) {
		return nil, nil
	}
	return []contract.Commit{{SHA: head, Author: "someone", Subject: "a commit nobody saw"}}, nil
}

// Compare finds what the test put into CodeHost.Clashes for the cards given, and Folders as they are.
func (c *Connector) Compare(_ context.Context, _ string, cards []contract.CardPlaces) (contract.Comparison, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out contract.Comparison
	if c.Code == nil {
		return out, nil
	}
	for _, p := range cards[0].Places {
		if slices.Contains(c.Code.Folders, p.Path) {
			out.Folders = append(out.Folders, p.Path)
			continue
		}
		for _, other := range cards[1:] {
			if slices.ContainsFunc(other.Places, func(o contract.Place) bool {
				return o.Path == p.Path && (o.From == 0 || p.From == 0 || o.From <= p.To+1 && p.From <= o.To+1)
			}) || slices.Contains(c.Code.Branch[other.Key], p.Path) {
				out.Clashes = append(out.Clashes, contract.Clash{Card: other.Key, File: p.Path})
			}
		}
	}
	return out, c.Code.CompareErr
}

// HandMerge says only main was merged since seen when head is CodeHost.Moved, with CodeHost.Hand as what was settled by hand.
func (c *Connector) HandMerge(_ context.Context, _, head, seen string) (string, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.Code == nil || head != c.Code.Moved || c.Code.NotOnlyMerge {
		return "", false, nil
	}
	return c.Code.Hand, true, nil
}

// Updates says how often the branch was brought up to date.
func (c *Connector) Updates() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Code.updates
}

// code answers the code profile's verbs for one card.
func (h *CodeHost) code(verb, card, sha string) ([]byte, error) {
	if h.Silent {
		return nil, fmt.Errorf("fake code host: %s: the host did not answer", verb)
	}
	if card == "" {
		return nil, fmt.Errorf("fake code host: %s without a card", verb)
	}
	if h.merged == nil {
		h.merged = map[string]bool{}
	}
	pr := "http://fake/pulls/" + card
	ci := func() map[string]any {
		st := h.CI
		if st == "" {
			st = "success"
		}
		return map[string]any{"state": st, "sha": h.head(card), "url": pr, "runs": []map[string]any{{"workflow": "ci.yml", "state": st, "url": "http://fake/runs/" + card}}, "detail": "ci.yml is " + st}
	}
	var out map[string]any
	switch verb {
	case "ci_status":
		out = ci()
		if h.Stale != "" {
			out["sha"] = h.Stale
		}
		out["merged"] = h.merged[card] || (h.Fence || h.FenceCard == card) && h.OwnerMerged
	case "ci_log":
		if h.LogFails > 0 {
			h.LogFails--
			return nil, errors.New(h.LogError)
		}
		out = map[string]any{"check": "ci.yml / quick", "url": "http://fake/runs/" + card, "log": h.Log}
		if h.Jobs != nil {
			out["jobs"] = h.Jobs
		}
	case "branch_open":
		out = map[string]any{"branch": "card/" + card, "sha": "base-" + sum(card), "url": "http://fake/src/card/" + card}
	case "mr_open":
		out = map[string]any{"number": 1, "url": pr, "sha": h.head(card)}
	case "merge":
		c := ci()
		switch {
		case sha != "" && sha != h.head(card) && !h.merged[card]:
			out = map[string]any{"result": "head_moved", "url": pr, "ci": c, "detail": "not merged: the branch is at another commit"}
		case sha == "" && !h.merged[card] && !((h.Fence || h.FenceCard == card) && h.OwnerMerged):
			out = map[string]any{"result": "refused", "url": pr, "ci": c, "detail": "no commit to merge was named"}
		case h.merged[card] || (h.Fence || h.FenceCard == card) && h.OwnerMerged:
			h.merged[card] = true
			out = map[string]any{"result": "merged", "already": true, "url": pr, "sha": "head-" + sum(card), "ci": c, "detail": "already merged"}
		case c["state"] != "success":
			out = map[string]any{"result": "ci_not_green", "url": pr, "ci": c, "detail": "not merged: the CI is " + h.CI}
		case h.BaseMoves > 0:
			h.BaseMoves--
			out = map[string]any{"result": "base_moved", "url": pr, "ci": c, "detail": "not merged: main has moved since this branch was made"}
		case h.Pending:
			out = map[string]any{"result": "pending", "url": pr, "ci": c, "detail": "Forgejo is still checking whether pull request 1 can be merged."}
		case h.Refuse != "":
			out = map[string]any{"result": "refused", "url": pr, "ci": c, "detail": h.Refuse}
		case h.Fence || h.FenceCard == card:
			out = map[string]any{"result": "needs_owner", "url": pr, "ci": c, "detail": "the request changes a protected (fence) path, so only the owner can merge it: " + pr}
		default:
			h.merged[card] = true
			out = map[string]any{"result": "merged", "url": pr, "sha": "head-" + sum(card), "ci": c, "detail": "fast-forwarded"}
		}
	default:
		return nil, fmt.Errorf("fake connector: no verb %q in the code profile", verb)
	}
	return json.Marshal(out)
}

// Merged says whether the fake code host merged the card's request.
func (c *Connector) Merged(card string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Code != nil && c.Code.merged[card]
}

// NewConnector returns an in-memory connector.
func NewConnector() *Connector { return &Connector{mem: map[string]int{}, calls: map[string]int{}} }

func (c *Connector) bump(kind, key string) int {
	if c.Dir == "" {
		c.mem[kind+"/"+key]++
		return c.mem[kind+"/"+key]
	}
	h := sha256.Sum256([]byte(key))
	p := filepath.Join(c.Dir, kind+"-"+hex.EncodeToString(h[:8]))
	n := c.count(kind, key) + 1
	os.MkdirAll(c.Dir, 0o777)
	os.WriteFile(p, []byte(strconv.Itoa(n)+" "+key+"\n"), 0o666)
	return n
}

func (c *Connector) count(kind, key string) int {
	if c.Dir == "" {
		return c.mem[kind+"/"+key]
	}
	h := sha256.Sum256([]byte(key))
	b, err := os.ReadFile(filepath.Join(c.Dir, kind+"-"+hex.EncodeToString(h[:8])))
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.Fields(string(b))[0])
	return n
}

// Published says how many times publish was called for this key (more than 1 is a double publish: after the first, effect_check says applied).
func (c *Connector) Published(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count("pub", key)
}

// Taken says how many restore points were really taken for this key.
func (c *Connector) Taken(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count("rp", key)
}

// Restored says how many times restore was called for this point id.
func (c *Connector) Restored(id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count("rs", id)
}

// Calls counts calls per verb (in memory).
func (c *Connector) Calls(verb string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[verb]
}

func (c *Connector) Call(ctx context.Context, project, verb string, in any) ([]byte, error) {
	if c.Delay != nil {
		if d := c.Delay(verb); d > 0 {
			cut := c.Limit > 0 && d > c.Limit
			if cut {
				d = c.Limit
			}
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if cut {
				if verb == "publish" {
					c.call(ctx, project, verb, in)
				}
				return nil, fmt.Errorf("the connector's %s timed out after %v", verb, c.Limit)
			}
		}
	}
	return c.call(ctx, project, verb, in)
}

func (c *Connector) call(ctx context.Context, project, verb string, in any) (out []byte, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var key string
	defer func() {
		if err == nil && c.AnswerLost != nil && c.AnswerLost(verb, key) {
			out, err = nil, fmt.Errorf("fake connector: %s was done and its answer was lost", verb)
		}
	}()
	if c.calls == nil {
		c.calls = map[string]int{}
		c.mem = map[string]int{}
	}
	c.calls[verb]++
	var m map[string]any
	if in != nil {
		b, _ := json.Marshal(in)
		json.Unmarshal(b, &m)
	}
	key, _ = m["key"].(string)
	if c.Err != nil {
		if err := c.Err(verb, key); err != nil {
			return nil, err
		}
	}
	if c.Code != nil {
		if verb == "manifest" {
			return []byte(`{"profile":"code","verbs":["manifest","health","branch_open","mr_open","ci_status","ci_log","merge"]}`), nil
		}
		card, _ := m["card"].(string)
		sha, _ := m["sha"].(string)
		return c.Code.code(verb, card, sha)
	}
	switch verb {
	case "manifest":
		return []byte(`{"verbs":["manifest","check","restore_point","verify","restore","publish","effect_check","health"],"publish_is_noop":false}`), nil
	case "health":
		return []byte(`{"ok":true,"problems":[],"points":{"front":"ok","page":"ok"}}`), nil
	case "check":
		if len(c.CheckProblems) > 0 {
			b, _ := json.Marshal(map[string]any{"ok": false, "problems": c.CheckProblems})
			return b, nil
		}
		return []byte(`{"ok":true,"problems":[]}`), nil
	case "restore":
		id, _ := m["id"].(string)
		c.bump("rs", id)
		if c.RestoreRefuse {
			return []byte(`{"ok":false,"detail":"refused by the fake connector"}`), nil
		}
		if c.RestoreDiffers != "" {
			b, _ := json.Marshal(map[string]any{"ok": false, "ran": true, "detail": c.RestoreDiffers})
			return b, nil
		}
		return []byte(`{"ok":true,"detail":"fake"}`), nil
	case "restore_point":
		if c.count("rp", key) == 0 {
			c.bump("rp", key)
		}
		return []byte(fmt.Sprintf(`{"id":"rp-%s","size_bytes":1024,"detail":"fake"}`, sum(key))), nil
	case "verify":
		return []byte(fmt.Sprintf(`{"verified":%v,"detail":"fake"}`, !c.Unverified)), nil
	case "effect_check":
		st := "not_applied"
		if c.count("pub", key) > 0 {
			st = "applied"
		}
		if c.Unknown {
			st = "unknown"
		}
		return []byte(fmt.Sprintf(`{"state":%q}`, st)), nil
	case "publish":
		if c.PublishRefuse {
			return []byte(`{"ok":false,"summary":"refused by the fake connector"}`), nil
		}
		c.bump("pub", key) // every call counts: effect_check answers applied after the first, so a second call is the engine publishing twice
		return []byte(fmt.Sprintf(`{"ok":true,"url":"http://fake/%s","summary":"published"}`, sum(key))), nil
	}
	return nil, fmt.Errorf("fake connector: no verb %q", verb)
}

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:6]) }

// DoublePublished lists the publish keys that were called more than once. After the first call effect_check answers applied, so a second call is the engine publishing twice.
func (c *Connector) DoublePublished() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	if c.Dir == "" {
		for k, n := range c.mem {
			if strings.HasPrefix(k, "pub/") && n > 1 {
				out = append(out, strings.TrimPrefix(k, "pub/"))
			}
		}
		return out
	}
	files, _ := filepath.Glob(filepath.Join(c.Dir, "pub-*"))
	for _, f := range files {
		b, _ := os.ReadFile(f)
		fs := strings.Fields(string(b))
		if len(fs) > 1 {
			if n, _ := strconv.Atoi(fs[0]); n > 1 {
				out = append(out, fs[1])
			}
		}
	}
	return out
}
