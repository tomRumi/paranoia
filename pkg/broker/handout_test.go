package broker

import (
	"context"
	"strings"
	"testing"
)

// failTheAudit makes the history refuse a secret.used row, as a database that cannot be written would, while every read still works.
func failTheAudit(t *testing.T, w *world) {
	t.Helper()
	if _, err := w.pool.Exec(context.Background(), `ALTER TABLE ao.history ADD CONSTRAINT audit_down CHECK (action <> 'secret.used') NOT VALID`); err != nil {
		t.Fatal(err)
	}
}

// A2.10: a secret leaves the vault only with its history row. When the row cannot be written, the call is a 5xx and the value is nowhere in the answer: a hand-out nobody can see is the
// one thing the journal exists to rule out. One helper (recordHandout) serves every path; each is called here with the audit down.
func TestARunsKeyIsNotHandedOutWhenItsHandOutCannotBeRecorded(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	envWithLogin(t, w) // what a run is handed is its tool credentials; the model key is not handed out
	w.serve()
	c, _ := w.admin(t, false)
	failTheAudit(t, w)
	code, out := post(c, "/runenv/"+w.key, "")
	if code < 500 || strings.Contains(out, toolPass) {
		t.Fatalf("runenv with the audit down: %d %s", code, out)
	}
}

func TestAConnectorsSecretIsNotHandedOutWhenItsHandOutCannotBeRecorded(t *testing.T) {
	w, call := connectorWorld(t, `{"mode":"idempotent","secrets":{"FAKE_SSH_KEY":"demo-ssh"}}`)
	failTheAudit(t, w)
	code, out := call("check", "{}")
	if code < 500 || strings.Contains(out, "FAKE_SSH_KEY=28 chars") || strings.Contains(out, "PROJECT-KEY") {
		t.Fatalf("a connector check with the audit down: %d %s", code, out)
	}
}

func TestAProvidersKeyIsNotHandedOutWhenItsHandOutCannotBeRecorded(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	const token = "sk-an" + "t-oat01-PROVIDER-TOKEN-0123456789abcdef"
	w.bao.set("agent_orchestrator", "providers/claude-max", map[string]any{"oauth_token": token})
	for _, q := range []string{
		`INSERT INTO ao.secret_refs(name,bao_path,bao_field,kind,label) VALUES ('providers/claude-max/oauth_token','agent_orchestrator/providers/claude-max','oauth_token','provider_key','claude-max')`,
		`INSERT INTO ao.providers(name,module,wire,base_url,auth,secret_ref_id) SELECT 'claude-max','claude','anthropic','https://api.anthropic.com','anthropic_oauth',id FROM ao.secret_refs WHERE name='providers/claude-max/oauth_token'`,
	} {
		if _, err := w.pool.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	c, a := w.admin(t, false)
	a.Connectors = installModules(t, builtinModules)
	failTheAudit(t, w)
	code, out := post(c, "/provider/claude-max/check", "")
	if code < 500 || strings.Contains(out, token) {
		t.Fatalf("a provider check with the audit down: %d %s", code, out)
	}
}

func TestASkillSourceTokenIsNotHandedOutWhenItsHandOutCannotBeRecorded(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.serve()
	ctx := context.Background()
	w.bao.set("agent_orchestrator", "credentials/forgejo-bot", map[string]any{"token": "BOT-TOKEN-0123456789abcdef"})
	for _, q := range []string{
		`INSERT INTO ao.secret_refs(name, bao_path, bao_field, connector_only, kind) VALUES ('credentials/forgejo-bot/token','agent_orchestrator/credentials/forgejo-bot','token',true,'tool')`,
		`INSERT INTO ao.skill_sources(name, kind, url, credential_id) SELECT 'acc','git','http://127.0.0.1:3030/paranoia-bot/acceptance-skills.git',id FROM ao.secret_refs WHERE name='credentials/forgejo-bot/token'`,
	} {
		if _, err := w.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	c, _ := w.admin(t, false)
	if code, out := post(c, "/skillsource/acc/git", ""); code != 200 || !strings.Contains(out, "BOT-TOKEN") {
		t.Fatalf("the token with the audit up: %d %s", code, out)
	}
	failTheAudit(t, w)
	if code, out := post(c, "/skillsource/acc/git", ""); code < 500 || strings.Contains(out, "BOT-TOKEN") {
		t.Fatalf("the token with the audit down: %d %s", code, out)
	}
}
