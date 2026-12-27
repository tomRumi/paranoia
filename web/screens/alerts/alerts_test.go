package alerts_test

import (
	"agent_orchestrator/web/webtest"
	"context"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/broker"
	dom "agent_orchestrator/pkg/domain/settings"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/alerts"
)

// fakePhone is the broker's side: it records sends, and answers the status the test sets, with the topic from the broker's own query (broker.OwnerTopic) over the database.
type fakePhone struct {
	mu   sync.Mutex
	sent []string
	st   broker.NotifyStatus
	db   *pgxpool.Pool
}

func (f *fakePhone) Notify(_ context.Context, title, text string, prio int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, title)
	return nil
}

func (f *fakePhone) NotifyStatus(ctx context.Context) (broker.NotifyStatus, error) {
	f.mu.Lock()
	st := f.st
	f.mu.Unlock()
	f.db.QueryRow(ctx, broker.OwnerTopic).Scan(&st.OwnerID, &st.Topic)
	return st, nil
}

func (f *fakePhone) set(st broker.NotifyStatus) { f.mu.Lock(); f.st = st; f.mu.Unlock() }

// The alert list on the status page (health slot): open alerts on top in words with cause and since when, Ack for the owner only, resolved ones greyed, the phone state;
// Ack logged and redrawn; the topic set in Settings > Notifications by the owner only, and the Test button sending through the broker. The rendered page is written out to look at.
func TestAlertListAckAndNotificationSettings(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.Exec(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','system')`)
	for _, lr := range [][2]string{{"boss", "owner"}, {"guest", "member"}, {"boss2", "owner"}} {
		login, role := lr[0], lr[1]
		hash, _ := core.HashPassword("a long enough password")
		var id int64
		pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user',$1) RETURNING id`, login).Scan(&id)
		pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,$2,$2,$3,$4)`, id, login, role, hash)
	}
	st := ops.Store{DB: pool}
	for _, a := range [][3]string{
		{"ready.disk", "The disk is 81% full. New runs are refused at 90%.", "readiness"},
		{"engine.loop", "The engine has not ticked for 75 s: the app runs, its workflow loop is stalled. Cards do not move.", "engine"},
		{"ci.red", "The last CI run (slice form, revision fa70cc1, finished 2026-11-11T22:46:49Z) is red: M0.6, M2.2 failed.", "ci"},
	} {
		if err := st.Raise(ctx, 0, a[0], a[1], a[2]); err != nil {
			t.Fatal(err)
		}
	}
	st.Resolve(ctx, "ready.disk")
	pool.Exec(ctx, `UPDATE ao.alerts SET pushed_at=now(), attempts=1 WHERE key='engine.loop'`)
	pool.Exec(ctx, `UPDATE ao.alerts SET attempts=2 WHERE key='ci.red'`)

	fs := &fakePhone{db: pool}
	fs.set(broker.NotifyStatus{Missing: "no ntfy server address is set (Settings > Notifications)"})
	beat := filepath.Join(t.TempDir(), "watchdog-heartbeat")
	srv := core.New(pool, 1)
	s := alerts.Register(core.Env{Core: srv, DB: pool, Admin: fs}, st, ops.Watchdog{Heartbeat: beat, Started: time.Now().Add(-time.Hour)})
	s.PhoneEvery = time.Nanosecond // each fingerprint below reads the status the test just set
	// the health page is branch A's; this stands in for it: its tiles' place, then the health slot, as the mockup lays it out
	srv.Mux.HandleFunc("GET /health", srv.Auth(true, func(w http.ResponseWriter, r *http.Request, u *core.User) {
		body := `<div class="scroll pb"><div class="pg w"><div class="calm" id="health-sum"><span class="state w" style="width:10px;height:10px"></span>(branch A's summary and tiles)</div><div class="grid2" style="align-items:start">` +
			string(srv.Sections(r.Context(), core.SlotHealth, u, "")) + `<div class="box"><div class="box-h">Recent failures</div><div class="lr" style="color:var(--muted)">(branch A)</div></div></div></div></div>`
		srv.Render(w, r, u, 200, core.Page{Title: "Health", Crumbs: []core.Crumb{{Label: "Health"}}, Body: template.HTML(body)})
	}))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	login := func(who string) *http.Client {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {who}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
			t.Fatalf("login %s", who)
		}
		return c
	}
	do := func(c *http.Client, method, path string, v url.Values, hx bool) (int, string) {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", ts.URL)
		if hx {
			req.Header.Set("HX-Request", "true")
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	boss, guest := login("boss"), login("guest")
	var loopID, ciID string
	pool.QueryRow(ctx, `SELECT (SELECT id::text FROM ao.alerts WHERE key='engine.loop'), (SELECT id::text FROM ao.alerts WHERE key='ci.red')`).Scan(&loopID, &ciID)

	// each look state, under its alert: the switch is off (no deputy-owner here), then a finding and a failed look
	s.Unattended = func(context.Context) (bool, error) { return false, nil }
	_, off := do(boss, "GET", "/health", nil, false)
	for _, want := range []string{`id="alerts-looks-off"`, `href="/settings/deputy"`, `data-look="waiting"`, "Not looked at yet:"} {
		if !strings.Contains(off, want) {
			t.Errorf("switched off, the page lacks %q", want)
		}
	}
	s.Unattended = func(context.Context) (bool, error) { return true, nil }
	fpBefore, _ := s.Fingerprint(ctx, "")
	if _, err := pool.Exec(ctx, `INSERT INTO ao.alert_looks(started_at, state, reason, ended_at) VALUES (now(),'failed','the model went away', now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.alert_look_items(look_id, alert_id, found, did, found_at) SELECT l.id, a.id, 'the loop is stuck', 'nothing: <b>', now() FROM ao.alert_looks l, ao.alerts a WHERE a.key='engine.loop'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.alert_look_items(look_id, alert_id) SELECT l.id, a.id FROM ao.alert_looks l, ao.alerts a WHERE a.key='ci.red'`); err != nil {
		t.Fatal(err)
	}
	if fp, _ := s.Fingerprint(ctx, ""); fp == fpBefore {
		t.Errorf("the fingerprint did not change with a look")
	}
	_, looked := do(boss, "GET", "/health", nil, false)
	for _, want := range []string{`data-look="found"`, "the loop is stuck", "nothing: &lt;b&gt;", `data-look="failed"`, "The deputy-owner&#39;s look failed: the model went away."} {
		if !strings.Contains(looked, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(looked, `id="alerts-looks-off"`) {
		t.Errorf("switched on and it says off")
	}

	_, page := do(boss, "GET", "/health", nil, false)
	out := filepath.Join(os.TempDir(), "ao-alerts-health.html")
	os.WriteFile(out, []byte(page), 0o644)
	t.Logf("rendered status page: %s", out)
	for _, want := range []string{`id="alerts"`, `<span class="small text-body-secondary num" id="alerts-open">2</span>`, "The engine has not ticked for 75 s", "engine, since just now, sent to the phone",
		"ci, since just now, not on the phone yet (2 tries)", `data-ack="` + loopID + `"`, `data-ack="` + ciID + `"`, `data-alert-resolved=`, "readiness, resolved just now",
		// an unconfigured broker: the words say what is missing, never "on"
		`<span class="badge spill warn">Phone alerts: not configured</span><span class="small text-body-secondary flex-grow-1 min-w-0">no ntfy server address is set (Settings &gt; Notifications).</span>`,
		`<span class="badge spill warn">Watchdog not working</span><span class="small text-body-secondary flex-grow-1 min-w-0">the watchdog has never run`} {
		if !strings.Contains(page, want) {
			t.Errorf("the status page lacks %q", want)
		}
	}
	if i, j := strings.Index(page, "The last CI run"), strings.Index(page, "The disk is 81%"); i < 0 || j < 0 || i > j {
		t.Errorf("open alerts are not above the resolved ones")
	}
	_, gpage := do(guest, "GET", "/health", nil, false)
	if strings.Contains(page, "Phone alerts on") || strings.Contains(page, "Phone alerts: last push ok") {
		t.Errorf("the status page says the phone works with nothing observed")
	}
	if strings.Contains(gpage, "data-ack=") || strings.Contains(gpage, "data-resolve=") || !strings.Contains(gpage, "The engine has not ticked") {
		t.Errorf("a member sees the list without Ack")
	}

	// htmx passes no attribute on from the section: a form that names no target and swap puts the box inside itself
	tpl, err := os.ReadFile("templates/section.html")
	if err != nil {
		t.Fatal(err)
	}
	if posts, whole := strings.Count(string(tpl), "hx-post="), len(regexp.MustCompile(`hx-post="[^"]*" hx-target="#alerts" hx-swap="outerHTML" hx-status:4xx="swap:none" hx-status:5xx="swap:none"`).FindAll(tpl, -1)); posts != 3 || whole != posts {
		t.Errorf("%d of %d alert forms swap the whole box, and no error answer", whole, posts)
	}

	fp0, _ := s.Fingerprint(ctx, "")
	if code, _ := do(guest, "POST", "/alerts/"+loopID+"/ack", nil, true); code != 403 {
		t.Errorf("a member acked: %d", code)
	}
	code, frag := do(boss, "POST", "/alerts/"+loopID+"/ack", nil, true)
	if code != 200 || !strings.HasPrefix(frag, `<div class="card" id="alerts"`) || strings.Contains(frag, `data-ack="`+loopID+`"`) || !strings.Contains(frag, "acknowledged by boss") {
		t.Errorf("ack: %d %s", code, frag)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.action='alert.acked' AND a.name='boss'`).Scan(&n)
	if n != 1 {
		t.Errorf("ack history rows: %d", n)
	}
	if fp1, _ := s.Fingerprint(ctx, ""); fp1 == fp0 {
		t.Errorf("the fingerprint did not change with the ack")
	}
	if code, _ := do(boss, "POST", "/alerts/999999/ack", nil, true); code != 404 {
		t.Errorf("ack of no alert: %d", code)
	}
	// an alert that closed while the page was open: the click gets the box as it is now, and nothing is written
	if err := st.Raise(ctx, 0, "gone.now", "It closes by itself.", "ci"); err != nil {
		t.Fatal(err)
	}
	var goneID string
	pool.QueryRow(ctx, `SELECT id::text FROM ao.alerts WHERE key='gone.now'`).Scan(&goneID)
	st.Resolve(ctx, "gone.now")
	for _, what := range []string{"resolve", "resend"} {
		code, frag := do(boss, "POST", "/alerts/"+goneID+"/"+what, url.Values{"why": {"x"}}, true)
		if code != 200 || !strings.HasPrefix(frag, `<div class="card" id="alerts"`) || !strings.Contains(frag, `data-alert-resolved="`+goneID+`"`) || !strings.Contains(frag, "The last CI run") {
			t.Errorf("%s of an alert that just closed: %d %s", what, code, frag)
		}
		if code, _ := do(boss, "POST", "/alerts/999999/"+what, url.Values{"why": {"x"}}, true); code != 404 {
			t.Errorf("%s of an unknown alert: %d", what, code)
		}
	}
	var wrote int
	if pool.QueryRow(ctx, `SELECT count(*) FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE a.name='boss' AND h.summary LIKE '%gone.now%'`).Scan(&wrote); wrote != 0 {
		t.Errorf("history rows for an alert that had closed: %d", wrote)
	}

	// resolve by hand: owner only, with why, logged with who and why
	if code, _ := do(guest, "POST", "/alerts/"+ciID+"/resolve", url.Values{"why": {"x"}}, true); code != 403 {
		t.Errorf("a member resolved: %d", code)
	}
	if code, _ := do(boss, "POST", "/alerts/"+ciID+"/resolve", nil, true); code != 400 {
		t.Errorf("a resolve without why: %d", code)
	}
	code, frag = do(boss, "POST", "/alerts/"+ciID+"/resolve", url.Values{"why": {"re-ran by hand, green"}}, true)
	if code != 200 || !strings.Contains(frag, "ci, resolved just now by boss: re-ran by hand, green") || strings.Contains(frag, `data-resolve="`+ciID+`"`) {
		t.Errorf("resolve: %d %s", code, frag)
	}
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history h JOIN ao.actors a ON a.id=h.actor_id WHERE h.action='alert.resolved' AND a.name='boss' AND h.summary LIKE '%re-ran by hand, green'`).Scan(&n)
	if n != 1 {
		t.Errorf("resolve history rows: %d", n)
	}

	// Settings > Notifications and phone
	_, set := do(boss, "GET", "/settings/notifications", nil, false)
	if !strings.Contains(set, `id="ntfy-topic"`) || !strings.Contains(set, `id="ntfy-url"`) || !strings.Contains(set, "NTFY_TOPIC_TOKEN") || !strings.Contains(set, "If the broker is down as well") ||
		!strings.Contains(set, "Alerts go to nobody&#39;s: no owner has set a topic") || !strings.Contains(set, `value="`+strconv.Itoa(int(ops.CIStale.Hours()))+`"`) {
		t.Errorf("settings page: %s", set)
	}
	if code, _ := do(guest, "POST", "/settings/notifications", url.Values{"topic": {"mine"}}, false); code != 403 {
		t.Errorf("a member set the topic: %d", code)
	}
	if code, _ := do(boss, "POST", "/settings/notifications", url.Values{"topic": {"bad topic!"}}, false); code != 400 {
		t.Errorf("a bad topic was taken: %d", code)
	}
	if code, body := do(boss, "POST", "/settings/notifications", url.Values{"topic": {"factory-owner"}, "ntfy_url": {"http://ntfy.example.org"}}, false); code != 400 || !strings.Contains(body, "must be https") {
		t.Errorf("an http address off this machine was taken: %d", code)
	}
	if code, body := do(boss, "POST", "/settings/notifications", url.Values{"topic": {"factory-owner"}, "ntfy_url": {"https://ntfy.example.org"}, "ci_stale_hours": {"30"}}, false); code != 200 || !strings.Contains(body, "Saved.") ||
		!strings.Contains(body, "Alerts go to factory-owner, your topic") {
		t.Errorf("save: %d", code)
	}
	var u, h string
	pool.QueryRow(ctx, `SELECT (SELECT value#>>'{}' FROM ao.settings WHERE key='ntfy_url'), (SELECT value#>>'{}' FROM ao.settings WHERE key='ci_stale_hours')`).Scan(&u, &h)
	if u != "https://ntfy.example.org" || h != "30" {
		t.Errorf("settings stored: %q %q", u, h)
	}
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.history WHERE action='notify.settings.saved' AND kind='config'`).Scan(&n)
	if n != 1 {
		t.Errorf("settings history rows: %d", n)
	}
	// the phone switches: one checkbox per alert cause, all on by default; a cause left unchecked is muted (one row, in the same history row as the page's other fields)
	_, set = do(boss, "GET", "/settings/notifications", nil, false)
	if !strings.Contains(set, `id="push-backup" name="push" value="backup" checked>`) || !strings.Contains(set, `name="seen" value="backup"`) {
		t.Errorf("the phone switches are not all on by default: %s", set)
	}
	form := url.Values{"topic": {"factory-owner"}, "ntfy_url": {"https://ntfy.example.org"}, "ci_stale_hours": {"30"}}
	for _, c := range dom.AlertCauses {
		form.Add("seen", c.Name)
		if c.Name != "backup" && c.Name != "host_memory" {
			form.Add("push", c.Name)
		}
	}
	if code, body := do(boss, "POST", "/settings/notifications", form, false); code != 200 || !strings.Contains(body, "Saved.") ||
		!strings.Contains(body, `id="push-backup" name="push" value="backup">`) || !strings.Contains(body, `id="push-host_units" name="push" value="host_units" checked>`) {
		t.Errorf("save with muted causes: %d %s", code, body)
	}
	var muted string
	pool.QueryRow(ctx, `SELECT value::text FROM ao.settings WHERE key='notify_muted_causes'`).Scan(&muted)
	if muted != `["backup", "host_memory"]` {
		t.Errorf("muted causes stored: %q", muted)
	}
	if code, _ := do(guest, "POST", "/settings/notifications", form, false); code != 403 {
		t.Errorf("a member set the phone switches: %d", code)
	}
	if code, body := do(boss, "POST", "/settings/notifications/test", nil, false); code != 200 || !strings.Contains(body, "Test notice sent") || len(fs.sent) != 1 || fs.sent[0] != "Factory: test" {
		t.Errorf("test: %d %v", code, fs.sent)
	}
	// two owners: the second sees their own (empty) topic field, and whose topic is used
	_, set2 := do(login("boss2"), "GET", "/settings/notifications", nil, false)
	if !strings.Contains(set2, `id="ntfy-topic" name="topic" value=""`) || !strings.Contains(set2, "Alerts go to factory-owner, the topic of boss") {
		t.Errorf("the second owner's settings: %s", set2)
	}
	// observed results, not the topic, drive the words
	ok, fail := time.Now().Add(-time.Minute), time.Now()
	fs.set(broker.NotifyStatus{Configured: true, LastOK: &ok})
	os.WriteFile(beat, []byte(fmt.Sprintf("%d ok\n", time.Now().Unix())), 0o644)
	fp2, _ := s.Fingerprint(ctx, "")
	_, page = do(boss, "GET", "/health", nil, false)
	if !strings.Contains(page, `<span class="badge spill ok">Phone alerts: last push ok at `) || !strings.Contains(page, "to ntfy topic factory-owner") ||
		!strings.Contains(page, `<span class="badge spill ok">Watchdog running</span>`) || !strings.Contains(page, " s ago: ok") || !strings.Contains(page, "if the broker is down as well, nothing can be sent") {
		t.Errorf("a configured broker with a push ok, and a running watchdog, are not said so")
	}
	fs.set(broker.NotifyStatus{Configured: true, LastOK: &ok, LastFail: &fail, LastError: "ntfy refused the message (HTTP 401): unauthorized"})
	if fp3, _ := s.Fingerprint(ctx, ""); fp3 == fp2 {
		t.Errorf("the fingerprint did not change with the phone's state")
	}
	_, page = do(boss, "GET", "/health", nil, false)
	if !strings.Contains(page, `<span class="badge spill warn">Phone alerts: last push failed at `) || !strings.Contains(page, "ntfy refused the message (HTTP 401): unauthorized") {
		t.Errorf("a failed push is not said so")
	}
	_, guestSet := do(guest, "GET", "/settings/notifications", nil, false)
	if strings.Contains(guestSet, `id="ntfy-topic"`) || !strings.Contains(guestSet, "factory-owner") {
		t.Errorf("a member can edit the topic, or does not see it")
	}
	// a given-up alert: Send again for the owner only, due at once
	st.Raise(ctx, 0, "ready.vault", "The vault is sealed.", "readiness")
	pool.Exec(ctx, `UPDATE ao.alerts SET next_try_at='infinity', attempts=1, push_error='ntfy refused the message (HTTP 401)' WHERE key='ready.vault'`)
	var vID string
	pool.QueryRow(ctx, `SELECT id::text FROM ao.alerts WHERE key='ready.vault'`).Scan(&vID)
	_, page = do(boss, "GET", "/health", nil, false)
	_, gpage = do(guest, "GET", "/health", nil, false)
	if !strings.Contains(page, `data-resend="`+vID+`"`) || !strings.Contains(page, "not sent to the phone: ntfy refused the message (HTTP 401)") || strings.Contains(gpage, "data-resend=") {
		t.Errorf("Send again: not offered to the owner, or offered to a member")
	}
	if code, _ := do(guest, "POST", "/alerts/"+vID+"/resend", nil, true); code != 403 {
		t.Errorf("a member sent again: %d", code)
	}
	if code, frag := do(boss, "POST", "/alerts/"+vID+"/resend", nil, true); code != 200 || strings.Contains(frag, `data-resend="`+vID+`"`) {
		t.Errorf("send again: %d", code)
	}
}
