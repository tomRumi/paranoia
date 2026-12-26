package broker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/ops"
)

// connectorWorld installs the fake connector as "fake" and gives the project "demo" that connector (root-owned in production, the test user here), gives the project a connector and a config naming one secret, and
// serves the admin socket with a runner.
func connectorWorld(t *testing.T, config string) (*world, func(verb, body string) (int, string)) {
	t.Helper()
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	root := t.TempDir()
	os.Chmod(root, 0o755)
	os.MkdirAll(filepath.Join(root, "fake"), 0o755) // installed by its name (the project's connector column), not by the project's slug
	src, err := os.ReadFile("../../seed/connectors/fake/connector")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "fake", "connector"), src, 0o755)
	w.bao.set("projects", "demo/ssh", map[string]any{"private_key": "PROJECT-KEY-0123456789abcdef"})
	w.bao.set("projects", "other/ssh", map[string]any{"private_key": "OTHER-KEY-0123456789abcdef"})
	for _, q := range []string{
		`INSERT INTO ao.secret_refs(name, bao_path, bao_field, connector_only) VALUES ('demo-ssh','projects/demo/ssh','private_key',true), ('other-ssh','projects/other/ssh','private_key',true)`,
	} {
		if _, err := w.pool.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.pool.Exec(context.Background(), `UPDATE ao.projects SET connector='fake', connector_config=$1::jsonb WHERE slug='demo'`, config); err != nil {
		t.Fatal(err)
	}
	c, a := w.admin(t, false)
	a.Connectors = &connector.Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}
	return w, func(verb, body string) (int, string) { return post(c, "/connector/demo/"+verb, body) }
}

// The app asks the broker to call a project's connector; the broker runs it as itself with the secrets the config names, and only those.
func TestTheAdminSocketRunsTheProjectsConnectorWithItsSecretsOnly(t *testing.T) {
	w, call := connectorWorld(t, `{"mode":"idempotent","secrets":{"FAKE_SSH_KEY":"demo-ssh"}}`)
	code, out := call("manifest", "")
	if code != 200 || !strings.Contains(out, `"effect_check"`) {
		t.Fatalf("manifest: %d %s", code, out)
	}
	code, out = call("check", "{}")
	if code != 200 || !strings.Contains(out, "FAKE_SSH_KEY=28 chars") {
		t.Fatalf("the connector did not get the secret the config names: %d %s", code, out)
	}
	if strings.Contains(out, "PROJECT-KEY") || strings.Contains(w.q(`(SELECT string_agg(summary,' ') FROM ao.history)`), "PROJECT-KEY") {
		t.Error("the secret value is in the answer or in the journal")
	}
	if h := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used' AND summary LIKE '%demo-ssh%connector%')`); h != "1" { // the check call only: a manifest says what the connector is, needs no secret and so reads none and records no hand-out
		t.Errorf("the hand-outs to the connector on record: %s, want one (the check's)", h)
	}
	var rp struct{ ID string }
	code, out = call("restore_point", `{"key":"restore:demo:card:u:p1:n3","card":"DEMO-1"}`)
	json.Unmarshal([]byte(out), &rp)
	if code != 200 || rp.ID == "" {
		t.Fatalf("restore_point: %d %s", code, out)
	}
	if code, out = call("verify", `{"id":"`+rp.ID+`"}`); code != 200 || !strings.Contains(out, `"verified": true`) {
		t.Fatalf("verify: %d %s", code, out)
	}
}

// PAR-207: a failed connector's whole reason reaches the caller through the app's own client, its secrets hidden.
func TestALongConnectorReasonArrivesWholeWithItsSecretsHidden(t *testing.T) {
	w, _ := connectorWorld(t, `{"secrets":{"FAKE_SSH_KEY":"demo-ssh"}}`)
	root := t.TempDir()
	os.Chmod(root, 0o755)
	os.MkdirAll(filepath.Join(root, "fake"), 0o755)
	os.WriteFile(filepath.Join(root, "fake", "connector"), []byte("#!/bin/sh\nprintf '%0900d token %s THE LAST WORDS' 0 \"$FAKE_SSH_KEY\" >&2\nexit 1\n"), 0o755)
	sock := filepath.Join(t.TempDir(), "admin.sock")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a := &Admin{B: w.b, Connectors: &connector.Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}}
	go a.Serve(ctx, sock)
	waitSock(sock)
	_, err := AdminClient{Sock: sock}.Call(ctx, "demo", "check", nil)
	if err == nil || !strings.Contains(err.Error(), "THE LAST WORDS") || strings.Contains(err.Error(), "PROJECT-KEY") {
		t.Fatalf("the reason is cut or holds the secret: %v", err)
	}
}

// A verb that needs no secret does not read the vault or write a secret.used row: the manifest is asked every few minutes by the CI reader and by the settings page, and a hand-out row
// for each would bury the history (8,600 a day). Every verb that touches the target still records its hand-out.
func TestAVerbThatNeedsNoSecretReadsNoVaultAndWritesNoHandOut(t *testing.T) {
	w, call := connectorWorld(t, `{"mode":"idempotent","secrets":{"FAKE_SSH_KEY":"demo-ssh"}}`)
	for i := 0; i < 3; i++ {
		if code, out := call("manifest", ""); code != 200 {
			t.Fatalf("manifest: %d %s", code, out)
		}
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used')`); n != "0" {
		t.Errorf("three manifests wrote %s secret.used rows", n)
	}
	if n := w.q(`(SELECT count(*) FROM ao.secret_refs WHERE name='demo-ssh' AND last_used_at IS NOT NULL)`); n != "0" {
		t.Errorf("a manifest marked the secret used")
	}
	if code, _ := call("health", "{}"); code != 200 {
		t.Fatalf("health: %d", code)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used')`); n != "1" {
		t.Errorf("a verb that touches the target wrote %s hand-out rows, want 1", n)
	}
}

// The one lister of the projects whose CI the code host holds (the alert and get_ci share it): a project with a connector, never an archived one.
func TestTheCodeProjectsListLeavesOutArchivedProjects(t *testing.T) {
	w, _ := connectorWorld(t, `{}`)
	list := ops.CodeProjects(w.pool)
	if got, err := list(context.Background()); err != nil || strings.Join(got, ",") != "demo" {
		t.Fatalf("with a connector: %v %v", got, err)
	}
	if _, err := w.pool.Exec(context.Background(), `UPDATE ao.projects SET archived_at=now() WHERE slug='demo'`); err != nil {
		t.Fatal(err)
	}
	if got, err := list(context.Background()); err != nil || len(got) != 0 {
		t.Errorf("an archived project is listed: %v %v", got, err)
	}
}

// The ways a call is refused, each in words and each with the project's own good call as its control (above).
func TestAConnectorCallThatIsNotAllowedIsRefusedInWords(t *testing.T) {
	_, call := connectorWorld(t, `{"secrets":{"FAKE_SSH_KEY":"other-ssh"}}`)
	if code, out := call("check", "{}"); code != 502 && code != 403 || !strings.Contains(out, "belongs to project") {
		t.Errorf("another project's secret was handed over: %d %s", code, out)
	}
	if code, out := call("nosuchverb", "{}"); code != 400 || !strings.Contains(out, "not a verb") {
		t.Errorf("unknown verb: %d %s", code, out)
	}
	w, call2 := connectorWorld(t, `{}`)
	if code, out := call2("publish", `{"key":"k"}`); code != 400 || !strings.Contains(out, "needs") {
		t.Errorf("publish without its input: %d %s", code, out)
	}
	w.pool.Exec(context.Background(), `UPDATE ao.projects SET connector=NULL WHERE slug='demo'`)
	if code, out := call2("manifest", ""); code != 409 || !strings.Contains(out, "no connector") {
		t.Errorf("a project without a connector: %d %s", code, out)
	}
	c, _ := w.admin(t, false) // an admin socket with no runner configured
	if code, out := post(c, "/connector/demo/manifest", ""); code != 503 || !strings.Contains(out, "no connectors") {
		t.Errorf("no runner: %d %s", code, out)
	}
	if code, _ := post(c, "/connector/nosuchproject/manifest", ""); code != 404 && code != 503 {
		t.Errorf("unknown project: %d", code)
	}
}
