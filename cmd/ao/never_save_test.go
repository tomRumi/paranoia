package main

import (
	"agent_orchestrator/web/webtest"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"agent_orchestrator/web/core"
	"agent_orchestrator/web/screens/setup"
)

// The owner edits the never list on Settings (web/screens/setup) and the run start reads it back (neverHosts): the two ends of one setting. A member's save is refused and the start's list is unchanged.
func TestTheNeverListTheOwnerSavesIsTheOneARunStartReads(t *testing.T) {
	ctx, pool := seeded(t, "ro", 992)
	srv := core.New(pool, 1)
	setup.Register(setup.Deps{Core: srv, DB: pool})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	login := func(name, role string) *http.Client {
		hash, _ := core.HashPassword("a long enough password")
		var id int64
		pool.QueryRow(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user',$1) RETURNING id`, name).Scan(&id)
		if _, err := pool.Exec(ctx, `INSERT INTO ao.users(id,login,display_name,role,password_hash) VALUES ($1,$2,$2,$3,$4)`, id, name, role, hash); err != nil {
			t.Fatal(err)
		}
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if resp, err := webtest.PostForm(c, ts.URL+"/login", url.Values{"login": {name}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
			t.Fatalf("login %s: %v %v", name, resp, err)
		}
		return c
	}
	save := func(c *http.Client, action, host string) (int, string) {
		req, _ := http.NewRequest("POST", ts.URL+"/settings/never-hosts", strings.NewReader(url.Values{"action": {action}, "host": {host}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", ts.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	read := func() []string {
		got, err := neverHosts(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if code, body := save(login("guest", "member"), "add", "member.example.test"); code != 403 || len(read()) != 0 {
		t.Fatalf("a member's save: %d %s; the start's list = %v", code, body, read())
	}
	boss := login("boss", "owner")
	if code, body := save(boss, "add", "real.example.test"); code != 303 {
		t.Fatalf("the owner's save: %d %s", code, body)
	}
	if got := read(); !reflect.DeepEqual(got, []string{"real.example.test"}) {
		t.Fatalf("the run start reads %v, want the host the owner added", got)
	}
	if code, _ := save(boss, "add", "bad host"); code != 422 || len(read()) != 1 {
		t.Fatalf("a bad host: %d, list %v", code, read())
	}
}
