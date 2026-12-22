package work

import (
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/web/core"
	"agent_orchestrator/web/webtest"
)

// A2.2: every write of the Work area refuses a member (a read-only login), whatever the page shows. The routes are read from Register, so a new one is walked too; each is posted with a
// form that would act (a real card, a real Inbox item, the fields the handler reads), and a refusal is a 403 that changes nothing in the database.
func TestEveryWriteOfTheWorkAreaRefusesAMember(t *testing.T) {
	ctx, pool, _, base := waitsWorldWith(t, true)
	key, item := waitCard(t, ctx, pool, "in the backlog", "idle", "", "question", "q?")
	pool.Exec(ctx, `UPDATE ao.cards SET stage_key='backlog', backlog_list='qualified' WHERE id=(SELECT card_id FROM ao.inbox_items WHERE id=$1)`, item)
	hash, _ := core.HashPassword("a long enough password")
	var id int64
	pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','mia') RETURNING id`).Scan(&id)
	if _, err := pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,'mia','mia','member',$2)`, id, hash); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	m := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := webtest.PostForm(m, base+"/login", url.Values{"login": {"mia"}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login: %v %v", resp, err)
	}
	src, err := os.ReadFile("work.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`HandleFunc\("POST ([^"]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(routes) < 15 {
		t.Fatalf("found %d POST routes in work.go, expected the Work area's whole set", len(routes))
	}
	state := func() string {
		var s string
		pool.QueryRow(ctx, `SELECT (SELECT coalesce(string_agg(c.id||c.title||c.state||c.priority||coalesce(c.backlog_list,'')||c.stage_key, ',' ORDER BY c.id),'') FROM ao.cards c)
			||(SELECT count(*) FROM ao.history)||(SELECT count(*) FROM ao.inbox_items WHERE status<>'open')||(SELECT count(*) FROM ao.cards)`).Scan(&s)
		return s
	}
	before := state()
	form := url.Values{"card": {key}, "list": {"later"}, "to": {""}, "priority": {"high"}, "title": {"x"}, "body": {"x"}, "op": {"add"}, "text": {"x"}, "project": {"demo"}, "criteria": {"x"},
		"action": {"approve"}, "decision": {"approve"}, "chosen": {"approve"}, "answer": {"x"}, "reason": {"x"}, "version": {"1"}, "comment": {"x"}}
	r := strings.NewReplacer("{slug}", "demo", "{key}", key, "{id}", fmt.Sprint(item), "{sha}", "0")
	for _, rt := range routes {
		path := r.Replace(rt[1])
		resp, err := webtest.PostForm(m, base+path, form)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 403 {
			t.Errorf("POST %s as a member: %d, want 403", rt[1], resp.StatusCode)
		}
		if now := state(); now != before {
			t.Errorf("POST %s as a member changed the database", rt[1])
			before = now
		}
	}
}
