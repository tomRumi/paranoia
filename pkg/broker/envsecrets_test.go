package broker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// The fake vault's login of a project's browser (ops/openbao/PATHS.md: projects/<slug>/browser-admin, fields username, password).
const (
	toolUser = "tool-admin-USER-4711"
	toolPass = "tool-admin-PASS-0815-xyz"
)

// envWithLogin gives every env version the two fields of the demo project's browser login as tool credentials: the user name for every run, the password for rw runs only.
func envWithLogin(t *testing.T, w *world) {
	t.Helper()
	ctx := context.Background()
	w.bao.set("projects", "demo/browser-admin", map[string]any{"username": toolUser, "password": toolPass})
	for _, q := range []string{
		`INSERT INTO ao.secret_refs(name, bao_path, bao_field) VALUES ('demo-login-user','projects/demo/browser-admin','username'), ('demo-login-pass','projects/demo/browser-admin','password')`,
		`UPDATE ao.env_versions SET secrets=jsonb_build_array(
			jsonb_build_object('secret_ref_id', (SELECT id FROM ao.secret_refs WHERE name='demo-login-user'), 'file_name', 'admin-user', 'in_ro', true),
			jsonb_build_object('secret_ref_id', (SELECT id FROM ao.secret_refs WHERE name='demo-login-pass'), 'file_name', 'admin-password', 'in_ro', false))`,
	} {
		if _, err := w.pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func files(g Grant) string {
	var n []string
	for _, f := range g.Files {
		n = append(n, f.File+"="+f.Ref.Name)
	}
	return strings.Join(n, ",")
}

// fn-envsecrets: a tool credential the env lists (env_versions.secrets) reaches the run's start as a file (design 7, "Tool credential"), is on record by name only, and is part of
// everything that hides the run's values: the transcript's /redact and the stored arguments of its tool calls.
func TestAnEnvsToolCredentialReachesTheRunAsAFileOnRecordByNameOnly(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	envWithLogin(t, w)
	w.serve()
	c, _ := w.admin(t, false)
	code, out := post(c, "/runenv/"+w.key, "")
	var got contract.RunSecrets
	json.Unmarshal([]byte(out), &got)
	if code != 200 || got.Files["admin-user"] != toolUser || got.Files["admin-password"] != toolPass || len(got.Files) != 2 {
		t.Fatalf("runenv: %d, files %v (%s)", code, got.Files, strings.ReplaceAll(strings.ReplaceAll(out, toolPass, "<pass>"), toolUser, "<user>"))
	}
	if got.Env["PROVIDER_API_KEY"] == "" {
		t.Error("the run has no placeholder for its model key (control)")
	}
	audit := w.q(`(SELECT coalesce(string_agg(summary, ' | '),'') FROM ao.history WHERE kind='secret' AND action='secret.used' AND run_id=$1 AND summary LIKE 'tool credentials %')`, w.runID)
	if !strings.Contains(audit, "demo-login-pass as /run/secrets/admin-password") || !strings.Contains(audit, "demo-login-user as /run/secrets/admin-user") {
		t.Errorf("the hand-out of the tool credentials is not on record by name: %q", audit)
	}
	if all := w.q(`(SELECT coalesce(string_agg(summary,' '),'') FROM ao.history)`); strings.Contains(all, toolPass) || strings.Contains(all, toolUser) {
		t.Error("a tool credential's value is in the journal")
	}
	if raw := w.q(`(SELECT grant_json::text FROM ao.runs WHERE id=$1)`, w.runID); strings.Contains(raw, toolPass) {
		t.Error("the grant carries the value")
	}
	text := "I typed " + toolPass + ` and {"u":"` + toolUser + `"}`
	if code, red := post(c, "/redact/"+w.key, text); code != 200 || strings.Contains(red, toolPass) || strings.Contains(red, toolUser) {
		t.Errorf("/redact leaves a tool credential in the transcript: %d %s", code, red)
	}
	callTool(t, w.session("site"), "get_page", map[string]any{"id": "login with " + toolPass})
	if args := w.q(`(SELECT coalesce(string_agg(args_redacted::text, ' '),'') FROM ao.tool_calls WHERE run_id=$1 AND tool='get_page')`, w.runID); args == "" || strings.Contains(args, toolPass) {
		t.Errorf("the stored arguments of a tool call carry a tool credential: %q", args)
	}
}

// An ro run gets only the credentials marked in_ro (design 7: "In ro only when in_ro"); a connector-only secret, another project's secret, a deleted one and a file name that is not one
// plain name are refused when the run is prepared, in words, as a configuration the owner fixes (errRefused: Opener.Open makes it grant_refused).
func TestAnROrunGetsOnlyInROCredentialsAndAForbiddenOneIsRefusedAtPrepare(t *testing.T) {
	w := newWorld(t, opts{mode: "ro"})
	envWithLogin(t, w)
	ctx := context.Background()
	g, err := BuildGrant(ctx, w.pool, w.key)
	if err != nil || files(g) != "admin-user=demo-login-user" {
		t.Fatalf("an ro run's files: %q (%v); want only the in_ro one", files(g), err)
	}
	w.pool.Exec(ctx, `UPDATE ao.runs SET mode='brainstorm' WHERE id=$1`, w.runID)
	if g, err := BuildGrant(ctx, w.pool, w.key); err != nil || files(g) != "admin-user=demo-login-user" {
		t.Fatalf("a brainstorm run is not rw: %q (%v)", files(g), err)
	}
	w.pool.Exec(ctx, `UPDATE ao.runs SET mode='rw' WHERE id=$1`, w.runID)
	if g, err := BuildGrant(ctx, w.pool, w.key); err != nil || files(g) != "admin-user=demo-login-user,admin-password=demo-login-pass" {
		t.Fatalf("an rw run gets both: %q (%v)", files(g), err)
	}
	refused := func(what, set, want string) {
		t.Helper()
		if _, err := w.pool.Exec(ctx, set); err != nil {
			t.Fatal(err)
		}
		_, err := BuildGrant(ctx, w.pool, w.key)
		if !errors.Is(err, errRefused) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want a refusal naming %q", what, err, want)
		}
	}
	w.pool.Exec(ctx, `INSERT INTO ao.secret_refs(name, bao_path, bao_field, connector_only) VALUES ('demo-ssh','projects/demo/ssh','private_key', true), ('other-login','projects/other/browser-admin','password', false)`)
	one := func(ref, file string) string {
		return `UPDATE ao.env_versions SET secrets=jsonb_build_array(jsonb_build_object('secret_ref_id', ` + ref + `, 'file_name', '` + file + `', 'in_ro', true))`
	}
	refused("a connector-only secret", one(`(SELECT id FROM ao.secret_refs WHERE name='demo-ssh')`, "key"), "connector only")
	refused("another project's secret", one(`(SELECT id FROM ao.secret_refs WHERE name='other-login')`, "pw"), `project "other"`)
	refused("a secret that is gone", one(`999999`, "pw"), "does not exist")
	refused("a path as the file name", one(`(SELECT id FROM ao.secret_refs WHERE name='demo-login-pass')`, "../config/role.md"), "plain file name")
	// fn-envsecrets-fix 1: a dotfile would be skipped by the harness's /run/secrets/* glob, and its value never masked
	refused("a dotfile", one(`(SELECT id FROM ao.secret_refs WHERE name='demo-login-pass')`, ".netrc"), "plain file name")
	// fn-envsecrets-fix 10: every entry is checked before the mode filters: an ro run is refused for a bad rw-only entry too (the env is wrong for every run)
	w.pool.Exec(ctx, `UPDATE ao.runs SET mode='ro' WHERE id=$1`, w.runID)
	refused("a bad entry the run would not get", `UPDATE ao.env_versions SET secrets=jsonb_build_array(
		jsonb_build_object('secret_ref_id', (SELECT id FROM ao.secret_refs WHERE name='demo-login-user'), 'file_name', 'admin-user', 'in_ro', true),
		jsonb_build_object('secret_ref_id', (SELECT id FROM ao.secret_refs WHERE name='demo-login-pass'), 'file_name', '../x', 'in_ro', false))`, "plain file name")
}

// fn-envsecrets-fix 15, 6: runenv decides again from the run's own row which tool credentials leave the vault (a grant_json that names others is refused, nothing handed out), and a
// value under redact.MinLen, which no redaction masks, is named so in the secret.used row.
func TestRunenvRechecksTheFilesAndNamesAValueTooShortToMask(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	envWithLogin(t, w)
	w.serve()
	c, _ := w.admin(t, false)
	ctx := context.Background()
	w.pool.Exec(ctx, `UPDATE ao.runs SET grant_json=jsonb_set(grant_json, '{files,0,ref,path}', '"other/browser-admin"') WHERE id=$1`, w.runID)
	if code, out := post(c, "/runenv/"+w.key, ""); code != 403 || strings.Contains(out, toolPass) || !strings.Contains(out, "other tool credentials") {
		t.Fatalf("a grant naming another secret: %d %s; want 403 and nothing handed out", code, strings.ReplaceAll(out, toolPass, "<pass>"))
	}
	g, err := BuildGrant(ctx, w.pool, w.key)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(g)
	w.pool.Exec(ctx, `UPDATE ao.runs SET grant_json=$2 WHERE id=$1`, w.runID, raw)
	w.bao.set("projects", "demo/browser-admin", map[string]any{"username": "short", "password": toolPass})
	if code, _ := post(c, "/runenv/"+w.key, ""); code != 200 {
		t.Fatalf("control: the grant as BuildGrant makes it is handed out: %d", code)
	}
	audit := w.q(`(SELECT coalesce(string_agg(summary, ' | '),'') FROM ao.history WHERE kind='secret' AND action='secret.used' AND run_id=$1 AND summary LIKE 'tool credentials %')`, w.runID)
	if !strings.Contains(audit, "admin-user (not masked: too short)") || strings.Contains(audit, "admin-password (not masked") {
		t.Errorf("the record does not say which value is too short to mask: %q", audit)
	}
}
