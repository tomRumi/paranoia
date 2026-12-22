package broker

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Design M3 §6.2: the app's fetch of a private skill source gets its credential's token from the broker for that one call, on record (the name, never the value). The broker,
// on its own role (the grant of migration 0729), holds the credential to the Skill sources picker's rule again: a project's credential, a secret file or a managed token is
// refused, whatever a row written by hand says; a public source gets no token; an unknown or local source is a 404.
func TestTheSkillSourceFetchGetsItsTokenForOneCall(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := w.pool.Exec(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	w.bao.set("agent_orchestrator", "credentials/forgejo-bot", map[string]any{"token": "BOT-TOKEN-0123456789abcdef"})
	w.bao.set("projects", "demo/skills", map[string]any{"value": "DEMO-TOKEN-0123456789abcdef"})
	w.bao.set("agent_orchestrator", "services/skills-test", map[string]any{"token": "MANAGED-0123456789abcdef"})
	exec(`INSERT INTO ao.secret_refs(name, bao_path, bao_field, connector_only, kind) VALUES ('credentials/forgejo-bot/token','agent_orchestrator/credentials/forgejo-bot','token',true,'tool'),
		('projects/demo/skills/value','projects/demo/skills','value',false,'tool'), ('credentials/gh/value','agent_orchestrator/credentials/gh','value',false,'file'),
		('services/skills-test/token','agent_orchestrator/services/skills-test','token',false,'managed')`)
	ref := func(name string) any { return w.q(`(SELECT id FROM ao.secret_refs WHERE name=$1)`, name) }
	exec(`INSERT INTO ao.skill_sources(name, kind, url, credential_id) VALUES ('acc','git','http://127.0.0.1:3030/paranoia-bot/acceptance-skills.git',$1::text::bigint),
		('public','git','https://git.example.test/team/skills.git',NULL), ('mine','git','https://git.example.test/demo.git',$2::text::bigint), ('filed','git','https://git.example.test/f.git',$3::text::bigint),
		('managed','git','https://git.example.test/m.git',$4::text::bigint)`,
		ref("credentials/forgejo-bot/token"), ref("projects/demo/skills/value"), ref("credentials/gh/value"), ref("services/skills-test/token"))

	cfg, err := pgxpool.ParseConfig(w.dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error { _, err := c.Exec(ctx, `SET ROLE ao_broker`); return err }
	bp, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bp.Close)
	a := &Admin{B: &Broker{Pool: bp, Vault: w.bao.client(t, "rid-r", 0)}}
	sock := filepath.Join(t.TempDir(), "admin.sock")
	cctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	go a.Serve(cctx, sock)
	c := &http.Client{Transport: &http.Transport{DialContext: func(cx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(cx, "unix", sock)
	}}}
	waitSock(sock)
	code, out := post(c, "/skillsource/acc/git", "")
	var g SkillSourceToken
	json.Unmarshal([]byte(out), &g)
	if code != 200 || g.Token != "BOT-TOKEN-0123456789abcdef" {
		t.Fatalf("the token of acc: %d %s", code, out)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used' AND summary='secret credentials/forgejo-bot/token handed to the fetch of skill source acc')`); n != "1" {
		t.Errorf("the hand-out is not on record: %s", n)
	}
	if code, out := post(c, "/skillsource/public/git", ""); code != 200 || strings.TrimSpace(out) != `{}` {
		t.Errorf("a public source: %d %s", code, out)
	}
	for _, name := range []string{"mine", "filed", "managed"} {
		if code, out := post(c, "/skillsource/"+name+"/git", ""); code != 403 || strings.Contains(out, "TOKEN") || strings.Contains(out, "MANAGED-") {
			t.Errorf("source %s: want 403 without a value, got %d %s", name, code, out)
		}
	}
	for _, name := range []string{"local", "nosuch"} {
		if code, _ := post(c, "/skillsource/"+name+"/git", ""); code != 404 {
			t.Errorf("source %s: want 404, got %d", name, code)
		}
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used' AND summary LIKE '%skill source%')`); n != "1" {
		t.Errorf("a refused hand-out was recorded: %s", n)
	}
}
