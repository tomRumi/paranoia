package broker

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/connector"
)

// LLD 4.2, R35: the app's git keeps the project's bare repository in step with the code host. The broker says where the repository is (the code connector's manifest, from the
// project's config) and hands the token for one git call, on record like a connector's hand-out; a project whose connector names no repository gets ok false, and no secret.
func TestTheAppGetsTheCodeHostAndTheTokenForOneGitCall(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	root := t.TempDir()
	os.Chmod(root, 0o755)
	src, err := os.ReadFile("../../connectors/forgejo/connector")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "forgejo"), 0o755)
	os.WriteFile(filepath.Join(root, "forgejo", "connector"), src, 0o755)
	w.bao.set("projects", "demo/forgejo", map[string]any{"token": "BOT-TOKEN-0123456789abcdef"})
	ctx := context.Background()
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := w.pool.Exec(ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO ao.secret_refs(name, bao_path, bao_field, connector_only) VALUES ('demo-forgejo','projects/demo/forgejo','token',true)`)
	exec(`UPDATE ao.projects SET connector='forgejo', connector_config=$1::jsonb WHERE slug='demo'`,
		`{"forgejo_url":"http://127.0.0.1:3030","repo":"paranoia/demo","base":"trunk","secrets":{"FORGEJO_TOKEN":"demo-forgejo"}}`)
	c, a := w.admin(t, false)
	a.Connectors = &connector.Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}
	code, out := post(c, "/git/demo", "")
	var g GitRemote
	json.Unmarshal([]byte(out), &g)
	if code != 200 || g != (GitRemote{OK: true, URL: "http://127.0.0.1:3030/paranoia/demo.git", Base: "trunk", Token: "BOT-TOKEN-0123456789abcdef"}) {
		t.Fatalf("the code host of demo: %d %s", code, out)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used' AND summary='secret demo-forgejo handed to git for the repository of demo')`); n != "1" {
		t.Errorf("the token's hand-out to git is not on record: %s", n)
	}
	exec(`UPDATE ao.projects SET connector_config='{"forgejo_url":"http://127.0.0.1:3030","repo":"paranoia/demo"}' WHERE slug='demo'`)
	if code, out := post(c, "/git/demo", ""); code != 409 || !strings.Contains(out, "names no secret for FORGEJO_TOKEN") {
		t.Errorf("a config without the token's secret: %d %s", code, out)
	}
	exec(`UPDATE ao.projects SET connector=NULL WHERE slug='demo'`)
	if code, out := post(c, "/git/demo", ""); code != 200 || strings.TrimSpace(out) != `{"ok":false}` {
		t.Errorf("a project with no connector: %d %s", code, out)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used')`); n != "1" {
		t.Errorf("a refused or empty answer handed a secret: %s hand-outs", n)
	}
}

// A verified delivery for a card's branch makes the card that waits at its merge due now, as the broker's own database role (the grant of migration 0721); a delivery that does
// not verify, or names another branch, changes nothing.
func TestAVerifiedDeliveryWakesTheCardWaitingAtItsMerge(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	ctx := context.Background()
	var card int64
	var key string
	if err := w.pool.QueryRow(ctx, `SELECT c.id, p.prefix||'-'||c.no FROM ao.runs r JOIN ao.cards c ON c.id=r.card_id JOIN ao.projects p ON p.id=c.project_id WHERE r.id=$1`, w.runID).Scan(&card, &key); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE ao.cards SET state='ready', due_at=now()+interval '1 hour' WHERE id=$1`,
		`INSERT INTO ao.effects(key,kind,policy,status,project_id,card_id) SELECT 'k:publish','publish','verify_first','started',project_id,id FROM ao.cards WHERE id=$1`,
	} {
		if _, err := w.pool.Exec(ctx, q, card); err != nil {
			t.Fatal(err)
		}
	}
	w.bao.set("agent_orchestrator", "services/forgejo-webhook", map[string]any{"secret": "hook-s3cret"})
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
	srv := httptest.NewServer((&Admin{B: &Broker{Pool: bp, Vault: w.bao.client(t, "rid-r", 0)}}).Webhook("agent_orchestrator"))
	t.Cleanup(srv.Close)
	deliver := func(branch, secret string) int {
		body := `{"ref":"refs/heads/` + branch + `","after":"abc","repository":{"full_name":"paranoia/demo"}}`
		m := hmac.New(sha256.New, []byte(secret))
		m.Write([]byte(body))
		req, _ := http.NewRequest("POST", srv.URL+WebhookPath, strings.NewReader(body))
		req.Header.Set("X-Forgejo-Event", "push")
		req.Header.Set("X-Forgejo-Signature", hex.EncodeToString(m.Sum(nil)))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	due := func() bool {
		var d time.Time
		w.pool.QueryRow(ctx, `SELECT due_at FROM ao.cards WHERE id=$1`, card).Scan(&d)
		return !d.After(time.Now())
	}
	if code := deliver("card/"+key, "not-the-secret"); code != 401 || due() {
		t.Fatalf("a delivery that does not verify: %d, due %v", code, due())
	}
	if code := deliver("card/"+key+"9", "hook-s3cret"); code != 200 || due() {
		t.Fatalf("another card's branch: %d, due %v", code, due())
	}
	if code := deliver("card/"+key, "hook-s3cret"); code != 200 || !due() {
		t.Fatalf("the card's own branch: %d, due %v", code, due())
	}
}
