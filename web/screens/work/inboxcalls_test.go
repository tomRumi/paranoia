package work

// A held call that waits for Do it is a line in its owner's Inbox (PAR-186), counted in the sidebar, gone when it is decided or its session or project ends.

import (
	"bufio"
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	pkgchat "agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/store/dbtest"
	"agent_orchestrator/web/core"
	"agent_orchestrator/web/webtest"
)

func heldCall(t *testing.T, ctx context.Context, pool *pgxpool.Pool, chat, run int64, status, kind string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `INSERT INTO ao.proposals(chat_id,run_id,source,name,tool,args,status,kind) VALUES ($1,$2,'toolserver','crm','send','{}',$3,$4)`, chat, run, status, kind); err != nil {
		t.Fatal(err)
	}
}

func signedIn(t *testing.T, base, name string) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp, err := webtest.PostForm(c, base+"/login", url.Values{"login": {name}, "password": {"a long enough password"}}); err != nil || resp.StatusCode != 303 {
		t.Fatalf("login %s: %v %v", name, resp, err)
	}
	return c
}

func TestAWaitingCallIsInItsOwnersInbox(t *testing.T) {
	ctx, pool, boss, base := waitsWorld(t)
	hash, _ := core.HashPassword("a long enough password")
	owner2 := dbtest.User(t, ctx, pool, "second", "owner", hash)
	dbtest.User(t, ctx, pool, "helper", "member", hash)
	var owner int64
	pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='boss'`).Scan(&owner)
	run, _, err := dbtest.InsertRun(ctx, pool, "held-inbox", "rw", "", 960)
	if err != nil {
		t.Fatal(err)
	}
	chatOf := func(by int64, project, schedule bool) (id int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id,created_by,title,project_id,schedule_id) SELECT a.id,$1,'weekly mail',CASE WHEN $2 THEN (SELECT id FROM ao.projects WHERE slug='demo') END,
			CASE WHEN $3 THEN (SELECT max(id) FROM ao.schedules) END FROM ao.agents a WHERE a.name='deputy-owner' RETURNING id`, by, project, schedule).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	line := func(chat int64) string { return `data-item="call-` + strconv.FormatInt(chat, 10) + `"` }
	sidebar := regexp.MustCompile(`(?s)data-nav="inbox".{0,400}`)
	empty := get(t, boss, base+"/inbox")
	if strings.Contains(empty, "call-") || !strings.Contains(empty, "Nothing needs you") {
		t.Fatalf("with nothing held:\n%s", empty)
	}

	mine := chatOf(owner, false, false)
	heldCall(t, ctx, pool, mine, run, "pending", "")
	heldCall(t, ctx, pool, mine, run, "pending", "")
	theirs := chatOf(owner2, false, false)
	heldCall(t, ctx, pool, theirs, run, "pending", "")
	notes := chatOf(owner, false, false)
	heldCall(t, ctx, pool, notes, run, "queued", "note")
	page := get(t, boss, base+"/inbox")
	if !strings.Contains(page, line(mine)) || !strings.Contains(page, "2 calls wait for your Do it") || !strings.Contains(page, `href="/chat/deputy-owner/`+strconv.FormatInt(mine, 10)+`"`) || strings.Contains(page, "Nothing needs you") {
		t.Errorf("the owner's Inbox lacks the line:\n%s", page)
	}
	if strings.Contains(page, line(theirs)) || strings.Contains(page, line(notes)) {
		t.Errorf("another owner's session and a memory note are not this owner's to do:\n%s", page)
	}
	if got := sidebar.FindString(empty); got == sidebar.FindString(page) {
		t.Errorf("the sidebar did not count it: %s", got)
	}
	if !strings.Contains(get(t, boss, base+"/inbox?f=approval"), line(mine)) || strings.Contains(get(t, boss, base+"/inbox?f=failure"), line(mine)) {
		t.Error("the line is listed under All and Approve only")
	}
	member := signedIn(t, base, "helper")
	if p := get(t, member, base+"/inbox"); strings.Contains(p, "call-") {
		t.Errorf("a member has no calls to do:\n%s", p)
	}

	// the open list is redrawn when a call starts to wait
	req, _ := http.NewRequest("GET", base+"/events?inbox=1", nil)
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := boss.Do(req.WithContext(cctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	time.Sleep(500 * time.Millisecond) // the stream's first look
	live := chatOf(owner, false, false)
	heldCall(t, ctx, pool, live, run, "pending", "")
	for sc := bufio.NewScanner(resp.Body); !strings.Contains(sc.Text(), line(live)); {
		if !sc.Scan() {
			t.Fatalf("the list was not redrawn with the new call: %v", sc.Err())
		}
	}

	// a schedule's session is every owner's
	if _, err := pool.Exec(ctx, `INSERT INTO ao.schedules(name,prompt,spec,next_run_at,created_by) VALUES ('s','p','daily at 06:00', now()+interval '1 day', $1)`, owner2); err != nil {
		t.Fatal(err)
	}
	sched := chatOf(owner2, false, true)
	heldCall(t, ctx, pool, sched, run, "pending", "")
	if !strings.Contains(get(t, boss, base+"/inbox"), line(sched)) {
		t.Error("a scheduled session's call is not in the owner's Inbox")
	}

	// a look at open alerts is the deputy-owner's own session, which every owner may open
	var looks int64
	if err := pool.QueryRow(ctx, `INSERT INTO ao.chats(agent_id,created_by,title,looks_at_alerts) SELECT a.id,u.id,'Alerts',true FROM ao.agents a, ao.actors u WHERE a.name='deputy-owner' AND u.name='deputy-owner' RETURNING id`).Scan(&looks); err != nil {
		t.Fatal(err)
	}
	heldCall(t, ctx, pool, looks, run, "pending", "")
	if !strings.Contains(get(t, boss, base+"/inbox"), line(looks)) {
		t.Error("an alert look's call is not in the owner's Inbox")
	}

	// decided, session ended, project archived
	pool.Exec(ctx, `UPDATE ao.proposals SET status='running' WHERE chat_id=$1`, mine)
	if strings.Contains(get(t, boss, base+"/inbox"), line(mine)) {
		t.Error("a decided call is still listed")
	}
	over := chatOf(owner, false, false)
	heldCall(t, ctx, pool, over, run, "pending", "")
	if !strings.Contains(get(t, boss, base+"/inbox"), line(over)) {
		t.Fatal("the session is not listed before it ends")
	}
	if err := (&pkgchat.Chats{R: &pkgchat.Runner{DB: pool}}).End(ctx, over, owner); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(get(t, boss, base+"/inbox"), line(over)) {
		t.Error("an ended session's call is still listed")
	}
	about := chatOf(owner, true, false)
	heldCall(t, ctx, pool, about, run, "pending", "")
	if !strings.Contains(get(t, boss, base+"/inbox"), line(about)) {
		t.Fatal("the project's session is not listed")
	}
	pool.Exec(ctx, `UPDATE ao.runs SET status='ok', ended_at=now() WHERE id=$1`, run)
	if err := provision.Archive(ctx, pool, "demo", owner); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(get(t, boss, base+"/inbox"), line(about)) {
		t.Error("an archived project's call is still listed")
	}
}
