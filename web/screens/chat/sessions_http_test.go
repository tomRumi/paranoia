package chat

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	pkgchat "agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/deputy"
	"agent_orchestrator/pkg/seed"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
)

func submit(t *testing.T, c *http.Client, base, path string, v url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", base+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", base)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// Each route of a session answers its own user; another owner is told it is not there, a schedule's session refuses, and the delete question names the backup times as they are set.
func TestTheRoutesOfASession(t *testing.T) {
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	hd := t.TempDir()
	os.WriteFile(filepath.Join(hd, "run"), []byte("#!/bin/sh\n"), 0o755)
	if _, err := seed.Apply(ctx, pool, "../../../seed", seed.Options{ProjectsDir: "../../../ci/fixtures/projects", HarnessDir: hd, ContractOK: true}); err != nil {
		t.Fatal(err)
	}
	hash, _ := core.HashPassword("a long enough password")
	boss := dbtest.User(t, ctx, pool, "boss", "owner", hash)
	dbtest.User(t, ctx, pool, "second", "owner", hash)
	var id, sched, scheduled int64
	newChat := `INSERT INTO ao.chats(agent_id, created_by, schedule_id) SELECT id, $1, $2 FROM ao.agents WHERE name='deputy-owner' RETURNING id`
	pool.QueryRow(ctx, newChat, boss, nil).Scan(&id)
	pool.QueryRow(ctx, `INSERT INTO ao.schedules(name, prompt, spec, next_run_at, created_by) VALUES ('Daily','Check.','daily at 06:00', now(), $1) RETURNING id`, boss).Scan(&sched)
	pool.QueryRow(ctx, newChat, boss, sched).Scan(&scheduled)
	pool.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, client_key, created_by) VALUES ($1,'user','Plan the release','a',$2)`, id, boss)
	pool.Exec(ctx, `INSERT INTO ao.messages(chat_id, role, body, reply_to, created_by) SELECT $1,'agent','Done.',id,$2 FROM ao.messages WHERE chat_id=$1`, id, boss)
	pool.Exec(ctx, `INSERT INTO ao.settings(key, value) VALUES ('backup_keep_daily','3') ON CONFLICT (key) DO UPDATE SET value=excluded.value`)
	r := &pkgchat.Runner{DB: pool, Instance: "t-chat", RunDir: t.TempDir()}
	chats := &pkgchat.Chats{R: r}
	srv := core.New(pool, 1)
	Register(core.Env{Core: srv, DB: pool}, Deps{Chats: chats, Checks: &deputy.Checks{DB: pool}})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	base := ts.URL
	own, other := login(t, base, "boss"), login(t, base, "second")
	agent := "/chat/deputy-owner/"
	path := agent + strconv.FormatInt(id, 10)

	before := 0
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.chats`).Scan(&before)
	if code, page := getPage(t, own, base, "/chat/deputy-owner/new"); code != 200 || !strings.Contains(page, `hx-post="/chat/deputy-owner/new"`) || strings.Contains(page, `id="end-session"`) {
		t.Errorf("the empty chat: %d", code)
	}
	var after int
	if pool.QueryRow(ctx, `SELECT count(*) FROM ao.chats`).Scan(&after); after != before {
		t.Error("opening the page stored a session")
	}
	_, page := getPage(t, own, base, "/chat/deputy-owner")
	if !strings.Contains(page, `aria-label="Actions for session Plan the release"`) || strings.Contains(page, `session-menu-`+strconv.FormatInt(scheduled, 10)) {
		t.Errorf("the list gives actions to its own sessions and none to a schedule's:\n%s", page)
	}

	for _, p := range []string{path + "/rename", path + "/delete"} {
		if code, _ := getPage(t, other, base, p); code != 404 {
			t.Errorf("another owner GET %s: %d", p, code)
		}
	}
	for _, do := range []string{"rename", "delete", "stop", "end"} {
		if code, _ := submit(t, other, base, path+"/"+do, url.Values{"title": {"mine"}}); code != 404 {
			t.Errorf("another owner POST %s: %d", do, code)
		}
		if code, _ := submit(t, own, base, agent+strconv.FormatInt(scheduled, 10)+"/"+do, url.Values{"title": {"mine"}}); code != 403 {
			t.Errorf("POST %s of a schedule's session: %d", do, code)
		}
	}

	if code, page := submit(t, own, base, path+"/rename", url.Values{"title": {"Release 2.2"}}); code != 200 || !strings.Contains(page, `class="cs-l">Release 2.2<`) {
		t.Errorf("rename: %d %s", code, page)
	}
	code, q := getPage(t, own, base, path+"/delete")
	if code != 200 || !strings.Contains(q, "Delete session “Release 2.2”?") || !strings.Contains(q, "3 daily and 8 weekly") || !strings.Contains(q, `id="delete-session"`) {
		t.Errorf("the question: %d %s", code, q)
	}
	if code, page := submit(t, own, base, path+"/end", nil); code != 200 || !strings.Contains(page, `id="ended"`) || !strings.Contains(page, "by boss") || !strings.Contains(page, `id="archived" open`) {
		t.Errorf("end: %d %s", code, page)
	}
	// a look at alerts: the owner reads it and can do nothing else in it
	var look int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id, title, created_by, looks_at_alerts) SELECT a.id, 'Alerts: the engine', s.id, true FROM ao.agents a, ao.actors s WHERE a.name='deputy-owner' AND s.name='system' RETURNING id`).Scan(&look); err != nil {
		t.Fatal(err)
	}
	lp := agent + strconv.FormatInt(look, 10)
	if code, page := getPage(t, own, base, lp); code != 200 || !strings.Contains(page, "It can be read, not written to.") || !strings.Contains(page, `class="comp d-none"`) || strings.Contains(page, `id="end-session"`) ||
		!strings.Contains(page, "Opened for alerts by the deputy-owner") || strings.Contains(page, `session-menu-`+strconv.FormatInt(look, 10)) {
		t.Errorf("the look session: %d %s", code, page)
	}
	for _, do := range []string{"/rename", "/delete", "/stop", "/end"} {
		if code, _ := submit(t, own, base, lp+do, url.Values{"title": {"mine"}, "text": {"Do it."}, "key": {"k-look"}}); code != 403 {
			t.Errorf("POST %s of a look session: %d", do, code)
		}
	}
	_, answer := submit(t, own, base, lp, url.Values{"text": {"Do it."}, "key": {"k-look"}})
	var typed int
	if pool.QueryRow(ctx, `SELECT count(*) FROM ao.messages WHERE chat_id=$1`, look).Scan(&typed); typed != 0 || !strings.Contains(answer, "nothing can be written") {
		t.Errorf("a send into a look session: %d stored, %s", typed, answer)
	}
	if _, err := pool.Exec(ctx, `UPDATE ao.chats SET ended_at=now(), ended_why='idle' WHERE id=$1`, look); err != nil {
		t.Fatal(err)
	}
	if code, page := getPage(t, own, base, lp); code != 200 || !strings.Contains(page, `id="ended"`) || !strings.Contains(page, "It can be read, not written to.") || strings.Contains(page, "Writing here") {
		t.Errorf("the ended look session: %d %s", code, page)
	}
	for v, want := range map[string]int{"0": 422, "169": 422, "x": 422} {
		if code, page := submit(t, own, base, "/settings/deputy/alert-hours", url.Values{"hours": {v}}); code != want || !strings.Contains(page, "The hours between looks at one problem are 1 to 168.") {
			t.Errorf("hours %q: %d %s", v, code, page)
		}
	}
	if code, _ := submit(t, own, base, "/settings/deputy/alert-hours", url.Values{"hours": {"12"}}); code != 303 {
		t.Errorf("hours 12: %d", code)
	}
	if _, page := getPage(t, own, base, "/settings/deputy"); !strings.Contains(page, `value="12"`) {
		t.Errorf("the saved hours are not shown: %s", page)
	}
	dbtest.User(t, ctx, pool, "guest", "member", hash)
	if code, _ := submit(t, login(t, base, "guest"), base, "/settings/deputy/alert-hours", url.Values{"hours": {"2"}}); code != 403 {
		t.Errorf("a member set the hours: %d", code)
	}
	var stored, rows string
	pool.QueryRow(ctx, `SELECT (SELECT value#>>'{}' FROM ao.settings WHERE key='alert_look_hours'), (SELECT count(*)::text FROM ao.history WHERE summary='alert_look_hours set to 12')`).Scan(&stored, &rows)
	if stored != "12" || rows != "1" {
		t.Errorf("hours stored %q, %s history rows", stored, rows)
	}
	if code, _ := submit(t, own, base, "/settings/deputy/source", url.Values{"project": {"demo"}}); code != 404 {
		t.Errorf("the save address of the retired source setting: %d", code)
	}
	// deleting the open session leads to the agent's empty chat
	own.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, _ := http.NewRequest("POST", base+path+"/delete", strings.NewReader("on="+strconv.FormatInt(id, 10)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", base)
	resp, err := own.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 303 || resp.Header.Get("Location") != "/chat/deputy-owner/new" {
		t.Errorf("delete: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if code, _ := getPage(t, own, base, path); code != 404 {
		t.Errorf("the deleted session's address: %d", code)
	}
}
