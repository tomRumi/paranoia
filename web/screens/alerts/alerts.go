// Package alerts is the owner's alert list on the status page (core.SlotHealth, mockup route health, the Alerts box) and Settings > Notifications and phone (the owner's ntfy topic, the ntfy server, the CI age limit).
// The alerts themselves are pkg/ops; this package draws them, takes the Ack, and edits the topic. Owned by branch v1-b-alerts.
package alerts

import (
	"agent_orchestrator/pkg/cut"
	"bytes"
	"context"
	"crypto/md5"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/deputy/looks"
	dom "agent_orchestrator/pkg/domain/settings"
	"agent_orchestrator/pkg/ops"
	stsvc "agent_orchestrator/pkg/service/settings"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

//go:embed templates/*.html
var tplFS embed.FS

// Order of the alert list in the health slot (web/README.md: B uses 30-49).
const Order = 30

// Store is what the screen needs of pkg/ops: the alerts, the owner's resolve by hand, and Send again of a given-up alert.
type Store interface {
	ops.Alerts
	ResolveByHand(ctx context.Context, id int64, who, why string) error
	SendAgain(ctx context.Context, id int64, who string) error
}

// Phone is the broker's side of phone alerts (broker.AdminClient): send one (the Test button) and say whether it can, with the last push's result.
type Phone interface {
	ops.Sender
	NotifyStatus(ctx context.Context) (broker.NotifyStatus, error)
}

// S holds the screen.
type S struct {
	core.Env
	Alerts   Store
	Settings *stsvc.Service // the Notifications save (pkg/service/settings); Register sets it on this database
	Phone    Phone          // nil: this instance has no broker; the page says so
	Watchdog ops.Watchdog   // the watchdog's heartbeat, read for its words
	// PhoneEvery is how long Fingerprint reuses the broker's status (it is polled; the status reads the vault): default 30 s. Draw and Settings always ask the broker.
	PhoneEvery time.Duration
	// Unattended is the switch for runs nobody asked for, which the Alerts box names when an alert wakes nobody.
	Unattended func(context.Context) (bool, error)
	tpl        *template.Template

	mu     sync.Mutex
	cached line
	at     time.Time
}

// Register adds the alert list to the health slot, the Ack, Resolve and Send again routes and the notifications page. The broker's admin client is e.Admin, asserted here once;
// wd is how the watchdog is read.
func Register(e core.Env, a Store, wd ops.Watchdog) *S {
	s := &S{Env: e, Alerts: a, Watchdog: wd, Unattended: (&deputy.Checks{DB: e.DB}).Unattended, Settings: &stsvc.Service{UoW: store.SettingsUnit{DB: e.DB}}}
	if e.Admin != nil {
		s.Phone = e.Admin.(Phone)
	}
	s.tpl = template.Must(template.New("").Funcs(core.Funcs()).Funcs(template.FuncMap{"ago": ago, "look": underAlert}).ParseFS(tplFS, "templates/*.html"))
	e.Core.AddSection(core.SectionDef{Slot: core.SlotHealth, Order: Order, Name: "alerts", Draw: s.Draw, Fingerprint: s.Fingerprint})
	m, au := e.Core.Mux, e.Core.Auth
	m.HandleFunc("POST /alerts/{id}/ack", au(false, s.ack))
	m.HandleFunc("POST /alerts/{id}/resolve", au(false, s.resolve))
	m.HandleFunc("POST /alerts/{id}/resend", au(false, s.resend))
	m.HandleFunc("GET /settings/notifications", au(true, s.settings))
	m.HandleFunc("POST /settings/notifications", au(false, s.save))
	m.HandleFunc("POST /settings/notifications/test", au(false, s.test))
	return s
}

// line is one observed state in words: Cls is the pill's (ok, warn, mu).
type line struct{ Cls, Pill, Words string }

// phone is the phone's state as the broker observes it: not configured (what is missing), the last push ok or failed (when, the words), or nothing pushed yet. Never "on" from a
// topic alone.
func (s *S) phone(ctx context.Context) (line, broker.NotifyStatus) {
	if s.Phone == nil {
		return line{"warn", "Phone alerts: not configured", "this instance has no broker, so nothing can be sent."}, broker.NotifyStatus{}
	}
	st, err := s.Phone.NotifyStatus(ctx)
	switch {
	case err != nil:
		return line{"warn", "Phone alerts: unknown", "the broker does not answer, so nothing can be sent now."}, st
	case !st.Configured:
		return line{"warn", "Phone alerts: not configured", st.Missing + "."}, st
	case st.LastFail != nil && (st.LastOK == nil || st.LastFail.After(*st.LastOK)):
		return line{"warn", "Phone alerts: last push failed " + at(*st.LastFail), st.LastError}, st
	case st.LastOK != nil:
		return line{"ok", "Phone alerts: last push ok " + at(*st.LastOK), "to ntfy topic " + st.Topic + "."}, st
	}
	return line{"mu", "Phone alerts: configured, nothing pushed yet", "to ntfy topic " + st.Topic + ", since the broker last started. Use Test in Settings to see one arrive."}, st
}

// phoneFresh is phone, remembered for phoneCached.
func (s *S) phoneFresh(ctx context.Context) (line, broker.NotifyStatus) {
	l, st := s.phone(ctx)
	s.mu.Lock()
	s.cached, s.at = l, time.Now()
	s.mu.Unlock()
	return l, st
}

// phoneCached is the phone's line as last read, asked again only after PhoneEvery: the fingerprint is polled by every open page, and each status reads the vault.
func (s *S) phoneCached(ctx context.Context) line {
	every := s.PhoneEvery
	if every <= 0 {
		every = 30 * time.Second
	}
	s.mu.Lock()
	l, at := s.cached, s.at
	s.mu.Unlock()
	if !at.IsZero() && time.Since(at) < every {
		return l
	}
	l, _ = s.phoneFresh(ctx)
	return l
}

// watchdog is the watchdog's state from its heartbeat: when it last ran and what that run did.
func (s *S) watchdog() line {
	r := s.Watchdog.Read()
	switch {
	case r.OK:
		return line{"ok", "Watchdog running", r.Words + ". A dead app reaches the phone through it; if the broker is down as well, nothing can be sent."}
	case r.Waiting:
		return line{"mu", "Watchdog: not seen yet", r.Words + "."}
	}
	return line{"warn", "Watchdog not working", r.Words + ": if the app dies, nothing reaches the phone."}
}

// lookVM is one alert's line about the deputy-owner's look; a Line with no State draws nothing.
type lookVM struct {
	Line     looks.Line
	ReadOnly string
}

func underAlert(l looks.Line, readOnly string) lookVM { return lookVM{l, readOnly} }

// Draw is the Alerts box: open alerts on top, in words, with cause and since when (and Ack and Resolve for the owner), then the recently resolved ones greyed, then the phone and
// the watchdog as observed.
func (s *S) Draw(ctx context.Context, u *core.User, _ string) (template.HTML, error) {
	list, err := s.Alerts.List(ctx)
	if err != nil {
		return "", err
	}
	open, ids := 0, make([]int64, len(list))
	for i, a := range list {
		ids[i] = a.ID
		if a.Open() {
			open++
		}
	}
	board, err := looks.View(ctx, s.DB, s.Unattended, time.Now(), ids)
	if err != nil {
		return "", err
	}
	ph, _ := s.phoneFresh(ctx)
	var b bytes.Buffer
	if err := s.tpl.ExecuteTemplate(&b, "section", map[string]any{"Alerts": list, "Open": open, "Looks": board.Lines, "Off": board.Off, "ReadOnly": looks.ReadOnlyWords, "CanAck": u.CanDecide(), "Phone": ph, "Watchdog": s.watchdog()}); err != nil {
		return "", err
	}
	return template.HTML(b.String()), nil
}

// Fingerprint changes with any alert row, what the Alerts box says of the deputy-owner's looks, the phone's observed state (as read within PhoneEvery), and the watchdog's.
func (s *S) Fingerprint(ctx context.Context, _ string) (string, error) {
	var v string
	err := s.DB.QueryRow(ctx, `SELECT count(*)::text||'/'||coalesce(max(id),0)::text||'/'||coalesce(max(greatest(opened_at, resolved_at, acked_at, pushed_at))::text,'')||'/'||
		coalesce(sum(attempts),0)::text||'/'||coalesce(string_agg(push_error,','),'') FROM ao.alerts`).Scan(&v)
	if err != nil {
		return "", err
	}
	list, err := s.Alerts.List(ctx)
	if err != nil {
		return "", err
	}
	ids := make([]int64, len(list))
	for i, a := range list {
		ids[i] = a.ID
	}
	board, err := looks.View(ctx, s.DB, s.Unattended, time.Now(), ids)
	ph := s.phoneCached(ctx)
	wd := s.watchdog()
	// the watchdog's pill only: its words carry an age that changes every second
	return fmt.Sprintf("%x", md5.Sum([]byte(fmt.Sprint(v, "|", board, "|", ph.Pill, ph.Words, "|", wd.Pill)))), err
}

// alertID is the path's alert id, or 0.
func alertID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func (s *S) ack(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "only the owner acknowledges alerts", http.StatusForbidden)
		return
	}
	s.answer(w, r, u, s.Alerts.Ack(r.Context(), alertID(r), u.Login), "acknowledged")
}

// resolve is the owner's resolve by hand: who and why go into history. If the problem is still there, its cause opens the next episode.
func (s *S) resolve(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "only the owner resolves alerts by hand", http.StatusForbidden)
		return
	}
	why := strings.TrimSpace(r.FormValue("why"))
	if why == "" {
		http.Error(w, "say why it is resolved", http.StatusBadRequest)
		return
	}
	s.answer(w, r, u, s.Alerts.ResolveByHand(r.Context(), alertID(r), u.Login, clipWords(why, 300)), "resolved")
}

// resend is the owner's Send again of an alert the notifier gave up on (after fixing what ntfy refused).
func (s *S) resend(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "only the owner sends an alert again", http.StatusForbidden)
		return
	}
	s.answer(w, r, u, s.Alerts.SendAgain(r.Context(), alertID(r), u.Login), "sent again")
}

// answer ends an Ack, a Resolve or a Send again: the redrawn box for htmx (it is its own hx-target), else back to the status page.
func (s *S) answer(w http.ResponseWriter, r *http.Request, u *core.User, err error, done string) {
	if errors.Is(err, ops.ErrNoAlert) {
		// an alert that closed (or was sent again) while the page was open gets the box as it is now
		var known bool
		if s.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM ao.alerts WHERE id=$1)`, alertID(r)).Scan(&known) != nil || !known {
			http.Error(w, "no such open alert", http.StatusNotFound)
			return
		}
		err = nil
	}
	if err != nil {
		http.Error(w, "the alert could not be "+done, http.StatusInternalServerError)
		return
	}
	if r.Header.Get("HX-Request") == "" {
		http.Redirect(w, r, "/health", http.StatusSeeOther)
		return
	}
	h, err := s.Draw(r.Context(), u, "")
	if err != nil {
		http.Error(w, done+"; the list could not be redrawn, reload the page", http.StatusInternalServerError)
		return
	}
	s.Core.Plain(w, http.StatusOK, h)
}

func clipWords(s string, n int) string {
	return cut.At(s, n)
}

func (s *S) settings(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showSettings(w, r, u, http.StatusOK, "", "")
}

// setting reads one ao.settings value as text ("" when unset).
func (s *S) setting(ctx context.Context, key string) string {
	var v string
	s.DB.QueryRow(ctx, `SELECT value#>>'{}' FROM ao.settings WHERE key=$1`, key).Scan(&v)
	return v
}

// showSettings is Settings > Notifications and phone. The topic field is the signed-in owner's own; "Alerts go to" is the topic the broker uses (broker.OwnerTopic: the first
// enabled owner with a topic), with whose it is, so two owners see the same answer.
func (s *S) showSettings(w http.ResponseWriter, r *http.Request, u *core.User, status int, msg, errText string) {
	ctx := r.Context()
	var own string
	s.DB.QueryRow(ctx, `SELECT coalesce(ntfy_topic,'') FROM ao.users WHERE id=$1`, u.ID).Scan(&own)
	ph, st := s.phoneFresh(ctx)
	used := "nobody's: no owner has set a topic"
	if st.Topic != "" {
		var who string
		s.DB.QueryRow(ctx, `SELECT login FROM ao.users WHERE id=$1`, st.OwnerID).Scan(&who)
		used = st.Topic + ", the topic of " + who
		if st.OwnerID == u.ID {
			used = st.Topic + ", your topic"
		}
	}
	ci := s.setting(ctx, "ci_stale_hours")
	if ci == "" {
		ci = strconv.Itoa(int(ops.CIStale.Hours()))
	}
	slow := s.setting(ctx, "card_slow_factor")
	if slow == "" {
		slow = strconv.FormatFloat(ops.CardSlowFactor, 'g', -1, 64)
	}
	muted, _ := s.Settings.MutedCauses(ctx) // a row that does not read shows every switch on, as the Notifier treats it
	type pushRow struct {
		Name, Label string
		On          bool
	}
	var push []pushRow
	for _, c := range dom.AlertCauses {
		push = append(push, pushRow{c.Name, c.Label, !slices.Contains(muted, c.Name)})
	}
	var b bytes.Buffer
	if err := s.tpl.ExecuteTemplate(&b, "settings", map[string]any{"Push": push, "Topic": own, "Used": used, "URL": s.setting(ctx, "ntfy_url"), "CIHours": ci, "SlowFactor": slow, "CanEdit": u.CanDecide(),
		"Phone": ph, "Watchdog": s.watchdog(), "Msg": msg, "Err": errText}); err != nil {
		b.Reset()
		b.WriteString("<pre>template error: " + template.HTMLEscapeString(err.Error()) + "</pre>")
	}
	s.Core.Render(w, r, u, status, core.Page{Title: "Notifications and phone", Crumbs: []core.Crumb{{Label: "Settings"}, {Label: "Notifications and phone"}}, Body: template.HTML(b.String())})
}

func (s *S) test(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "only the owner sends a test", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var snd ops.Sender
	if s.Phone != nil {
		snd = s.Phone
	}
	if err := ops.Test(ctx, snd); err != nil {
		s.showSettings(w, r, u, http.StatusBadGateway, "", "Not sent: "+err.Error())
		return
	}
	s.showSettings(w, r, u, http.StatusOK, "Test notice sent through the broker.", "")
}

func or(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// at is a moment in words: "at 14:05 UTC" today, else with the date.
func at(t time.Time) string {
	t = t.UTC()
	if t.Format("2006-01-02") == time.Now().UTC().Format("2006-01-02") {
		return "at " + t.Format("15:04 UTC")
	}
	return "at " + t.Format("Jan 2 15:04 UTC")
}

// ago is a time in words, relative to now.
func ago(v any) string {
	var t time.Time
	switch x := v.(type) {
	case time.Time:
		t = x
	case *time.Time:
		if x == nil {
			return ""
		}
		t = *x
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return t.UTC().Format("Jan 2 15:04 UTC")
}
