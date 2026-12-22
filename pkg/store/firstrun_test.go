package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/store/dbtest"
)

func firstRunDB(t *testing.T) (context.Context, store.FirstRun, func(q string, a ...any) int) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.Open(ctx, dbtest.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	n := func(q string, a ...any) int {
		var c int
		if err := pool.QueryRow(ctx, q, a...).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	return ctx, store.FirstRun{DB: pool}, n
}

// The token is printed once and stored only as its sha256.
func TestFirstRunTokenIsStoredHashed(t *testing.T) {
	ctx, fr, n := firstRunDB(t)
	tok, err := fr.Issue(ctx, time.Hour)
	if err != nil || len(tok) < 40 {
		t.Fatalf("issue: %q %v", tok, err)
	}
	sum := sha256.Sum256([]byte(tok))
	if n(`SELECT count(*) FROM ao.first_run_tokens WHERE token_sha256=$1`, hex.EncodeToString(sum[:])) != 1 {
		t.Fatal("the row must hold the token's sha256")
	}
	if n(`SELECT count(*) FROM ao.first_run_tokens WHERE token_sha256 = $1 OR token_sha256 LIKE '%'||$1||'%'`, tok) != 0 {
		t.Fatal("the clear token is stored")
	}
}

// Single use: the second account made with the same token is refused, and so is the first-run page's Check.
func TestFirstRunTokenWorksOnce(t *testing.T) {
	ctx, fr, n := firstRunDB(t)
	tok, _ := fr.Issue(ctx, time.Hour)
	if err := fr.Check(ctx, tok); err != nil {
		t.Fatal("a fresh token must check:", err)
	}
	if _, err := fr.CreateOwner(ctx, tok, "owner", "$argon2id$x"); err != nil {
		t.Fatal(err)
	}
	if n(`SELECT count(*) FROM ao.users WHERE role='owner'`) != 1 || n(`SELECT count(*) FROM ao.first_run_tokens WHERE used_at IS NOT NULL`) != 1 {
		t.Fatal("one owner, one spent token")
	}
	if _, err := fr.CreateOwner(ctx, tok, "second", "$argon2id$x"); err == nil {
		t.Fatal("the token worked twice")
	}
	if n(`SELECT count(*) FROM ao.users`) != 1 {
		t.Fatal("a second user was made")
	}
}

func TestFirstRunTokenExpires(t *testing.T) {
	ctx, fr, n := firstRunDB(t)
	tok, _ := fr.Issue(ctx, time.Hour)
	n(`WITH u AS (UPDATE ao.first_run_tokens SET expires_at = now() - interval '1 second' RETURNING 1) SELECT count(*) FROM u`)
	if err := fr.Check(ctx, tok); !errors.Is(err, store.ErrTokenInvalid) {
		t.Fatalf("expired token checks as %v", err)
	}
	if _, err := fr.CreateOwner(ctx, tok, "owner", "$argon2id$x"); !errors.Is(err, store.ErrTokenInvalid) || n(`SELECT count(*) FROM ao.users`) != 0 {
		t.Fatalf("an expired token made an account: %v", err)
	}
}

// Once an owner exists (made here by the CLI path), no token checks, issues or creates, even one that was unspent and fresh.
func TestFirstRunIsRefusedOnceAnOwnerExists(t *testing.T) {
	ctx, fr, n := firstRunDB(t)
	tok, _ := fr.Issue(ctx, time.Hour)
	if err := store.SetPassword(ctx, fr.DB, "cli-owner", "owner", "$argon2id$x"); err != nil {
		t.Fatal(err)
	}
	if err := fr.Check(ctx, tok); !errors.Is(err, store.ErrOwnerExists) {
		t.Fatalf("check: %v", err)
	}
	if _, err := fr.CreateOwner(ctx, tok, "owner", "$argon2id$x"); !errors.Is(err, store.ErrOwnerExists) {
		t.Fatalf("create: %v", err)
	}
	if _, err := fr.Issue(ctx, time.Hour); !errors.Is(err, store.ErrOwnerExists) {
		t.Fatalf("issue: %v", err)
	}
	if n(`SELECT count(*) FROM ao.users`) != 1 {
		t.Fatal("a user was added")
	}
}

// A new token ends the earlier unspent one; a taken login or a bad login leaves the token unspent so the person can try again.
func TestFirstRunReissueAndRetry(t *testing.T) {
	ctx, fr, _ := firstRunDB(t)
	old, _ := fr.Issue(ctx, time.Hour)
	tok, _ := fr.Issue(ctx, time.Hour)
	if err := fr.Check(ctx, old); !errors.Is(err, store.ErrTokenInvalid) {
		t.Fatalf("the earlier token still works: %v", err)
	}
	if _, err := fr.CreateOwner(ctx, tok, "bad login!", "h"); !errors.Is(err, store.ErrLoginInvalid) {
		t.Fatalf("bad login: %v", err)
	}
	if err := fr.Check(ctx, tok); err != nil {
		t.Fatalf("the token was spent by a refused form: %v", err)
	}
	if _, err := fr.DB.Exec(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('user','taken') ; INSERT INTO ao.users(id,login,display_name,role,password_hash) SELECT id,'taken','taken','member','x' FROM ao.actors WHERE name='taken'`); err != nil {
		t.Fatal(err)
	}
	if _, err := fr.CreateOwner(ctx, tok, "taken", "h"); !errors.Is(err, store.ErrLoginTaken) {
		t.Fatalf("taken login: %v", err)
	}
	if err := fr.Check(ctx, tok); err != nil {
		t.Fatalf("a taken login spent the token: %v", err)
	}
	if err := fr.Check(ctx, strings.Repeat("x", 43)); !errors.Is(err, store.ErrTokenInvalid) {
		t.Fatalf("an unknown token: %v", err)
	}
}

// A login that is an existing actor's name (the system actor, an agent) is refused: it must not attach a password to that actor. The token stays unspent. The CLI path shares the rule,
// except for resetting the same user.
func TestFirstRunRefusesALoginThatIsAnActorName(t *testing.T) {
	ctx, fr, n := firstRunDB(t)
	fr.DB.Exec(ctx, `INSERT INTO ao.actors(kind,name) VALUES ('system','system'), ('agent','coder')`)
	tok, _ := fr.Issue(ctx, time.Hour)
	for _, login := range []string{"system", "coder"} {
		if _, err := fr.CreateOwner(ctx, tok, login, "h"); !errors.Is(err, store.ErrLoginTaken) {
			t.Fatalf("%s: %v", login, err)
		}
		if err := store.SetPassword(ctx, fr.DB, login, "owner", "h"); !errors.Is(err, store.ErrLoginTaken) {
			t.Fatalf("set-password %s: %v", login, err)
		}
	}
	if err := fr.Check(ctx, tok); err != nil {
		t.Fatalf("a refused login spent the token: %v", err)
	}
	if n(`SELECT count(*) FROM ao.users`) != 0 {
		t.Fatal("a user was attached to an existing actor")
	}
	if err := store.SetPassword(ctx, fr.DB, "carol", "member", "h1"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPassword(ctx, fr.DB, "carol", "member", "h2"); err != nil {
		t.Fatalf("resetting the same user: %v", err)
	}
	if n(`SELECT count(*) FROM ao.users WHERE login='carol' AND password_hash='h2'`) != 1 {
		t.Fatal("the reset did not change the password")
	}
}

// A disabled owner is still an owner: a token cannot make a second one.
func TestFirstRunSeesADisabledOwner(t *testing.T) {
	ctx, fr, _ := firstRunDB(t)
	tok, _ := fr.Issue(ctx, time.Hour)
	if err := store.SetPassword(ctx, fr.DB, "boss", "owner", "h"); err != nil {
		t.Fatal(err)
	}
	fr.DB.Exec(ctx, `UPDATE ao.users SET disabled_at=now()`)
	if has, err := store.HasOwner(ctx, fr.DB); err != nil || !has {
		t.Fatalf("a disabled owner row: %v %v", has, err)
	}
	if _, err := fr.CreateOwner(ctx, tok, "second", "h"); !errors.Is(err, store.ErrOwnerExists) {
		t.Fatalf("second owner: %v", err)
	}
}

// The checklist reads real state: a project that people work in turns its item done; nothing else does by itself.
func TestSetupStateReadsTheRealState(t *testing.T) {
	ctx, fr, _ := firstRunDB(t)
	items, err := store.SetupState(ctx, fr.DB)
	if err != nil || len(items) != 6 {
		t.Fatalf("%v %d", err, len(items))
	}
	want := []string{"/integrations/providers", "/integrations/code-hosts", "/integrations/skills", "/integrations/tools", "/integrations/credentials", "/projects/new"}
	for i, it := range items {
		if it.Href != want[i] || it.Done {
			t.Errorf("item %d %s: href %s done %v", i, it.Key, it.Href, it.Done)
		}
	}
	if store.SetupDone(items) {
		t.Fatal("nothing is set up on an empty database")
	}
	fr.DB.Exec(ctx, `INSERT INTO ao.providers(name,wire,base_url,auth,enabled,last_test_ok) VALUES ('p','openai','http://x','none',true,true)`)
	fr.DB.Exec(ctx, `INSERT INTO ao.secret_refs(name,bao_path,kind) VALUES ('c','secret/c','tool'), ('m','secret/m','managed')`)
	items, _ = store.SetupState(ctx, fr.DB)
	if !items[0].Done || !items[4].Done || items[1].Done || items[5].Done {
		t.Fatalf("provider and credential done, others not: %+v", items)
	}
	fr.DB.Exec(ctx, `UPDATE ao.providers SET last_test_ok=false`)
	items, _ = store.SetupState(ctx, fr.DB)
	if items[0].Done {
		t.Fatal("a provider whose check failed is not done")
	}
}

// b8 / c12 (real runs 2 and 3): the board's setup list counts only what the owner added, and each line says what it counted. A provider's key and a code host's token are not "a credential"
// (they were added on their own steps); the box's own skill source `local` and a tool server nobody checked are named, not counted.
func TestSetupLinesSayWhatTheyCounted(t *testing.T) {
	ctx, fr, _ := firstRunDB(t)
	counted := func() map[string]string {
		items, err := store.SetupState(ctx, fr.DB)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for _, it := range items {
			m[it.Key] = it.Counted
		}
		return m
	}
	for k, v := range counted() {
		if v == "" {
			t.Errorf("the line %s says nothing about what it counted", k)
		}
	}
	if got := counted()["skills"]; !strings.Contains(got, "local") {
		t.Errorf("the skills line does not name the box's own source: %q", got)
	}
	fr.DB.Exec(ctx, `INSERT INTO ao.providers(name,wire,base_url,auth,enabled,last_test_ok) VALUES ('claude-max','openai','http://x','none',true,true)`)
	fr.DB.Exec(ctx, `INSERT INTO ao.secret_refs(name,bao_path,kind) VALUES ('claude-key','providers/claude-max','provider_key'), ('bot-token','forgejo/bot','tool'), ('hook','forgejo/hook','tool')`)
	fr.DB.Exec(ctx, `INSERT INTO ao.code_hosts(name,module,web_url,api_url,host_config,token_ref_id,webhook_ref_id) SELECT 'forgejo','forgejo','http://f','http://f/api','{"url_key":"u","repo_key":"r","token_env":"t"}',
		(SELECT id FROM ao.secret_refs WHERE name='bot-token'), (SELECT id FROM ao.secret_refs WHERE name='hook')`)
	items, _ := store.SetupState(ctx, fr.DB)
	for _, it := range items {
		if it.Key == "credentials" && it.Done {
			t.Errorf("a provider key and a code host's token count as the owner's credential: %q", it.Counted)
		}
	}
	if got := counted()["provider"]; !strings.Contains(got, "claude-max") {
		t.Errorf("the provider line does not name what it counted: %q", got)
	}
	fr.DB.Exec(ctx, `INSERT INTO ao.secret_refs(name,bao_path,kind) VALUES ('mine','kept/mine','tool')`)
	items, _ = store.SetupState(ctx, fr.DB)
	for _, it := range items {
		if it.Key == "credentials" && (!it.Done || !strings.Contains(it.Counted, "mine") || strings.Contains(it.Counted, "bot-token")) {
			t.Errorf("the owner's own credential: done %v, counted %q", it.Done, it.Counted)
		}
	}
}

// c12 (real run 4): what the owner adds counts. A skill source that was fetched ok and a tool server whose check was green turn their lines Done and are named in them; the box's own
// sources, never fetched or checked, stay named but not counted, and the line says what to do about them.
func TestTheOwnersSkillSourceAndToolServerTurnTheirLinesDone(t *testing.T) {
	ctx, fr, _ := firstRunDB(t)
	line := func(key string) store.SetupItem {
		items, err := store.SetupState(ctx, fr.DB)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.Key == key {
				return it
			}
		}
		t.Fatalf("no line %s", key)
		return store.SetupItem{}
	}
	fr.DB.Exec(ctx, `INSERT INTO ao.mcp_servers(name,transport,command,ro_strategy) VALUES ('shipped-tool','stdio','{x}','no_writes')`) // a server of the product's own, never checked
	for _, k := range []string{"skills", "tools"} {
		if it := line(k); it.Done || !strings.Contains(it.Counted, "yet: open the page and ") {
			t.Errorf("%s with nothing of the owner's: done %v, %q (it must say what to do)", k, it.Done, it.Counted)
		}
	}
	for _, q := range []string{`INSERT INTO ao.skill_sources(name,kind,url,last_fetch_ok) VALUES ('mine-src','git','http://127.0.0.1:1/s.git',true)`,
		`INSERT INTO ao.mcp_servers(name,transport,command,ro_strategy,last_check_ok) VALUES ('mine-tool','stdio','{x}','no_writes',true)`} {
		if _, err := fr.DB.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for k, name := range map[string]string{"skills": "mine-src", "tools": "mine-tool"} {
		if it := line(k); !it.Done || !strings.Contains(it.Counted, name) {
			t.Errorf("%s after the owner added %s: done %v, %q", k, name, it.Done, it.Counted)
		}
	}
}

// Bundle U item 5: a step nothing asks for reads Optional, not Not done, and does not hold the setup open. No project page asks for a skill source or an owner's credential; a tool server is
// asked for only where a project's steps call a slot nothing fills (SetupNeeds.Tools, from the project pages' own gaps).
func TestSetupStepsNothingAsksForAreOptional(t *testing.T) {
	ctx, fr, _ := firstRunDB(t)
	opt := func(need store.SetupNeeds) map[string]bool {
		items, err := store.SetupStateFor(ctx, fr.DB, need)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, it := range items {
			m[it.Key] = it.Optional
		}
		return m
	}
	if m := opt(store.SetupNeeds{}); !m["skills"] || !m["tools"] || !m["credentials"] || m["provider"] || m["code-host"] || m["project"] {
		t.Fatalf("with nothing asked for: %v", m)
	}
	if m := opt(store.SetupNeeds{Tools: true}); m["tools"] || !m["skills"] {
		t.Fatalf("a project asks for a tool server: %v", m)
	}
	items, _ := store.SetupState(ctx, fr.DB)
	for i := range items {
		if items[i].Key == "provider" || items[i].Key == "code-host" || items[i].Key == "project" {
			items[i].Done = true
		}
	}
	if !store.SetupDone(items) {
		t.Fatal("the optional steps hold the setup open")
	}
}

// UX pass 2026-11-23, should-fix 2: the setup list names what it counted in the words of the page of the step (a credential's name, not its vault path) and says how many; a long list is
// cut to a few names and a count, never every internal id.
func TestSetupLinesUseDisplayNamesAndACount(t *testing.T) {
	ctx, fr, _ := firstRunDB(t)
	counted := func(key string) string {
		items, err := store.SetupState(ctx, fr.DB)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.Key == key {
				return it.Counted
			}
		}
		t.Fatalf("no line %s", key)
		return ""
	}
	fr.DB.Exec(ctx, `INSERT INTO ao.secret_refs(name,bao_path,kind) VALUES ('credentials/acc-skills-jr1/value','credentials/acc-skills-jr1','tool'), ('credentials/acc-skills-jr1/user','credentials/acc-skills-jr1','tool'), ('projects/jr1/site-login/password','projects/jr1/site-login','tool')`)
	got := counted("credentials")
	for _, want := range []string{"Counted 2:", "acc-skills-jr1", "site-login"} {
		if !strings.Contains(got, want) {
			t.Errorf("the credentials line lacks %q: %s", want, got)
		}
	}
	if strings.Contains(got, "credentials/") || strings.Contains(got, "/value") || strings.Contains(got, "projects/") {
		t.Errorf("the credentials line shows a vault path: %s", got)
	}
	for _, n := range []string{"a1", "b2", "c3", "d4", "e5"} {
		fr.DB.Exec(ctx, `INSERT INTO ao.mcp_servers(name,transport,command,ro_strategy) VALUES ($1,'stdio','{x}','no_writes')`, n)
	}
	got = counted("tools")
	if strings.Contains(got, "e5") || !strings.Contains(got, "yet: open the page and ") || !strings.Contains(got, "none checked ok") {
		t.Errorf("a long list is not cut, or the action is gone: %s", got)
	}
	if !regexp.MustCompile(`the page lists \d+`).MatchString(got) {
		t.Errorf("the line does not say how many the page lists: %s", got)
	}
}
