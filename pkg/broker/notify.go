package broker

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/domain/settings"
)

// Ntfy is how the broker publishes the owner's alerts (POST /notify on the admin socket) and reports whether it can (GET /notify). The broker resolves everything a message needs
// itself, so a caller (the app's notifier, the watchdog when the app is dead) sends only title, text and priority:
//   - the ntfy server: ao.settings ntfy_url, set by the owner in Settings > Notifications (GUI first); https, or http only to this machine (NtfyURLProblem);
//   - the topic: OwnerTopic, from the database;
//   - the publish token: the vault (ops/openbao/PATHS.md: agent_orchestrator/services/ntfy, field token), read for each call and put only into the request's Authorization header:
//     never into a reply, a log line or the app.
//
// The address and topic are read at start and every ConfTTL (Keep), and the last known ones outlive a database outage, so a dead database does not silence the watchdog's push.
type Ntfy struct {
	DB    *pgxpool.Pool // where the address and the topic are read (as the role ao_broker)
	Mount string        // default agent_orchestrator
	Path  string        // default services/ntfy
	Field string        // default token
	HTTP  *http.Client

	mu      sync.Mutex
	conf    ntfyConf
	confAt  time.Time
	sent    []time.Time // the messages delivered in the last RateWindow (a failed push does not count)
	pending int         // pushes under way: they hold a place under RateMax until they end
	told    bool        // the "more alerts" notice was delivered in this window
	last    NotifyStatus
	sigKey  []byte // the HMAC key of NotifyStatus.Config, random per process
}

// The limits of /notify: ntfy takes 4096 bytes of message, so title and text are each clipped to MaxBytes; at most RateMax messages per RateWindow reach the phone, then one
// notice that more are on the Health page, then none until the window frees.
const (
	MaxBytes   = 4000
	RateMax    = 30
	RateWindow = 10 * time.Minute
	ConfTTL    = 30 * time.Second
)

// NotifyStatus is what GET /notify answers: whether the broker can push (what is missing, in words, when it cannot), where to, and the last push's observed result.
type NotifyStatus struct {
	Configured bool       `json:"configured"`
	Missing    string     `json:"missing,omitempty"`
	Topic      string     `json:"topic,omitempty"`
	OwnerID    int64      `json:"owner_id,omitempty"` // the owner whose topic it is
	LastOK     *time.Time `json:"last_ok_at,omitempty"`
	LastFail   *time.Time `json:"last_fail_at,omitempty"`
	LastError  string     `json:"last_error,omitempty"` // the words of the last failure
	// Config changes whenever the server, the topic or the token does (an HMAC with a key that never leaves this process, so it says nothing about the token; it also changes
	// when the broker restarts). The app's notifier tries an alert it gave up on again when Config differs from the one it was refused under. "" when not configured.
	Config string `json:"config,omitempty"`
}

type ntfyConf struct {
	url, topic string
	owner      int64
}

// OwnerTopic is the query for where the owner's alerts go: the ntfy topic of the first enabled owner (lowest id) who set one in Settings > Notifications. With two owners, both see
// on Settings whose topic is used. "" when no owner has set one.
const OwnerTopic = `SELECT id, ntfy_topic FROM ao.users WHERE role='owner' AND disabled_at IS NULL AND coalesce(ntfy_topic,'')<>'' ORDER BY id LIMIT 1`

// NtfyURLProblem says, in words, why u cannot be the ntfy server, "" when it can: an https address, or http only to this machine (the token must not cross a network in clear).
func NtfyURLProblem(u string) string { return settings.NtfyURLProblem(u) }

// current is the address and topic: the cached ones while younger than ConfTTL, else read again; when that fails, the last known ones.
func (n *Ntfy) current(ctx context.Context) (ntfyConf, error) {
	n.mu.Lock()
	c, at := n.conf, n.confAt
	n.mu.Unlock()
	if !at.IsZero() && time.Since(at) < ConfTTL {
		return c, nil
	}
	if err := n.refresh(ctx); err != nil {
		if !at.IsZero() { // the last known address and topic: a dead database must not silence the watchdog
			return c, nil
		}
		return c, fmt.Errorf("the ntfy settings cannot be read: %s", shorten(err))
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.conf, nil
}

func (n *Ntfy) refresh(ctx context.Context) error {
	if n.DB == nil {
		return errors.New("the broker has no database")
	}
	var nc ntfyConf
	err := n.DB.QueryRow(ctx, `SELECT coalesce((SELECT value#>>'{}' FROM ao.settings WHERE key='ntfy_url'),''), coalesce(o.id,0), coalesce(o.ntfy_topic,'')
		FROM (SELECT 1) one LEFT JOIN (`+OwnerTopic+`) o ON true`).Scan(&nc.url, &nc.owner, &nc.topic)
	if err != nil {
		return err
	}
	n.put(nc)
	return nil
}

// Keep reads the address and topic at once and every ConfTTL until ctx ends, so the cache is warm before the first push and stays fresh; a read that fails keeps the last known.
func (n *Ntfy) Keep(ctx context.Context) {
	for {
		n.refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(ConfTTL):
		}
	}
}

func (n *Ntfy) put(c ntfyConf) { n.mu.Lock(); n.conf, n.confAt = c, time.Now(); n.mu.Unlock() }
func (n *Ntfy) forget()        { n.mu.Lock(); n.conf, n.confAt = ntfyConf{}, time.Time{}; n.mu.Unlock() }
func (n *Ntfy) loaded() bool   { n.mu.Lock(); defer n.mu.Unlock(); return !n.confAt.IsZero() }

// signature is NotifyStatus.Config for this address, topic and token.
func (n *Ntfy) signature(c ntfyConf, tok string) string {
	n.mu.Lock()
	if n.sigKey == nil {
		n.sigKey = make([]byte, 32)
		rand.Read(n.sigKey)
	}
	m := hmac.New(sha256.New, n.sigKey)
	n.mu.Unlock()
	m.Write([]byte(c.url + "\n" + c.topic + "\n" + tok))
	return hex.EncodeToString(m.Sum(nil))[:16]
}

// ready resolves the address, the topic and the token; missing says in words what is not there.
func (a *Admin) ntfyReady(ctx context.Context) (n *Ntfy, c ntfyConf, tok, missing string) {
	n = a.Ntfy
	if n == nil {
		return nil, c, "", "this broker does not send phone alerts"
	}
	c, err := n.current(ctx)
	switch {
	case err != nil:
		return n, c, "", err.Error()
	case NtfyURLProblem(c.url) != "":
		return n, c, "", NtfyURLProblem(c.url)
	case c.topic == "":
		return n, c, "", "no owner has set an ntfy topic (Settings > Notifications)"
	case a.B.Vault == nil:
		return n, c, "", "the broker has no vault, so it holds no ntfy token"
	}
	tok, err = a.B.Vault.Read(ctx, or(n.Mount, "agent_orchestrator"), or(n.Path, "services/ntfy"), or(n.Field, "token"))
	if err != nil {
		return n, c, "", "the ntfy token cannot be read from the vault: " + shorten(err)
	}
	if strings.TrimSpace(tok) == "" {
		return n, c, "", "the ntfy token in the vault is empty (services/ntfy, field token)"
	}
	return n, c, tok, ""
}

// notify publishes {title, text, priority} to the owner's topic with the broker's token. Answers: 200 sent; 400 a bad request; 503 not configured (words; try again later);
// 422 ntfy refused it (its words; trying again will not help: Refusal); 429 over the rate limit (try again later); 502 ntfy failed or did not answer, its own 429 and 408 included
// (try again).
func (a *Admin) notify(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title    string `json:"title"`
		Text     string `json:"text"`
		Priority int    `json:"priority"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil || strings.TrimSpace(in.Text) == "" {
		http.Error(w, "refused: a text is required", http.StatusBadRequest)
		return
	}
	if in.Priority < 1 || in.Priority > 5 {
		in.Priority = 3
	}
	n, c, tok, missing := a.ntfyReady(r.Context())
	if missing != "" {
		http.Error(w, "phone alerts are not configured: "+missing, http.StatusServiceUnavailable)
		return
	}
	title, text, over := clipBytes(or(in.Title, "Factory"), MaxBytes), clipBytes(in.Text, MaxBytes), false
	limited := fmt.Sprintf("not sent: %d messages in %s already; the phone was told to see Health", RateMax, RateWindow)
	n.mu.Lock()
	cut := time.Now().Add(-RateWindow)
	for len(n.sent) > 0 && n.sent[0].Before(cut) {
		n.sent = n.sent[1:]
	}
	if len(n.sent)+n.pending < RateMax {
		n.told = false
	} else {
		over = true
		if n.told {
			n.mu.Unlock()
			http.Error(w, limited, http.StatusTooManyRequests)
			return
		}
		n.told = true
		title, text, in.Priority = "Factory: more alerts", "More alerts than the phone is sent in 10 minutes: see the Health page for all of them.", 4
	}
	n.pending++
	n.mu.Unlock()

	code, err := n.publish(r.Context(), tok, c.url, c.topic, title, text, in.Priority)
	now := time.Now()
	n.mu.Lock()
	n.pending--
	if err == nil {
		n.sent = append(n.sent, now)
		n.last.LastOK = &now
	} else {
		n.told = n.told && !over // a notice that did not arrive was not told
		n.last.LastFail, n.last.LastError = &now, strings.ReplaceAll(err.Error(), tok, "[redacted]")
	}
	words := n.last.LastError
	n.mu.Unlock()
	switch {
	case err != nil && Refusal(code):
		http.Error(w, words, http.StatusUnprocessableEntity)
	case err != nil:
		http.Error(w, words, http.StatusBadGateway)
	case over:
		http.Error(w, limited, http.StatusTooManyRequests)
	default:
		json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}
}

// Refusal says that an HTTP answer refuses the request itself, so sending it again unchanged will not help: a 4xx, except 408 (timed out) and 429 (too many: later). The one rule
// for ntfy's answers here and the broker's (AdminError.Permanent).
func Refusal(code int) bool {
	return code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests
}

// notifyStatus answers GET /notify: configured or not (what is missing), the topic, and the last push's observed result.
func (a *Admin) notifyStatus(w http.ResponseWriter, r *http.Request) {
	n, c, tok, missing := a.ntfyReady(r.Context())
	var st NotifyStatus
	if n != nil {
		n.mu.Lock()
		st = n.last
		n.mu.Unlock()
	}
	st.Configured, st.Missing, st.Topic, st.OwnerID = missing == "", missing, c.topic, c.owner
	if missing == "" {
		st.Config = n.signature(c, tok)
	}
	json.NewEncoder(w).Encode(st)
}

// publish sends one message; code is ntfy's HTTP status (0: no answer).
func (n *Ntfy) publish(ctx context.Context, tok, server, topic, title, text string, prio int) (int, error) {
	body, _ := json.Marshal(map[string]any{"topic": topic, "title": title, "message": text, "priority": prio})
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(server, "/")+"/", bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("the ntfy address is not usable")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	hc := n.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("ntfy does not answer: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != 200 {
		return resp.StatusCode, fmt.Errorf("ntfy refused the message (HTTP %d): %s", resp.StatusCode, cut.Short(string(bytes.TrimSpace(b)), 400))
	}
	return 200, nil
}

// clipBytes cuts s to at most n bytes, at a character boundary, ending in "…".
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n-len("…")]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "…"
}

func or(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
