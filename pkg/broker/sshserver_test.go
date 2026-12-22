package broker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sshWorld is a world whose environment also lists the broker's own SSH server, with a vault entry holding the key and the known_hosts of an in-process SSH server.
func sshWorld(t *testing.T, mode string) (*world, *sshd) {
	t.Helper()
	w := newWorld(t, opts{mode: mode})
	s := newSSHD(t)
	w.bao.set("agent_orchestrator", "credentials/ops-key", map[string]any{"private_key": string(s.clientPK), "known_hosts": string(s.knownHosts())})
	for _, q := range []string{
		`INSERT INTO ao.secret_refs(name, bao_path, bao_field, kind) VALUES ('credentials/ops-key/private_key','agent_orchestrator/credentials/ops-key','private_key','broker')`,
		`INSERT INTO ao.mcp_servers(name, transport, url, rw_secret_ref_id, ro_strategy, auth_scheme) SELECT 'hosts','http','builtin://ssh', id, 'gateway_allowlist', 'ssh_key' FROM ao.secret_refs WHERE name='credentials/ops-key/private_key'`,
		`UPDATE ao.env_versions SET mcp_server_ids=(SELECT array_agg(id) FROM ao.mcp_servers WHERE name IN ('site','hosts'))`,
	} {
		if _, err := w.pool.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return w, s
}

// allowLoopback is the stand-in for the operator's private-ok.conf that lets the tests reach their own server on 127.0.0.1 (as CI names a range squid may reach).
func (w *world) allowLoopback() {
	p := filepath.Join(w.t.TempDir(), "private-ok.conf")
	os.WriteFile(p, []byte("acl private_ok dst 127.0.0.1/32\n"), 0o644)
	w.b.SSHPrivateOKFile = p
}

// The SSH server goes the gateway's way: the run is offered `run` only where it may write (a new tool starts as write), the call is a tool_calls row, the key is nowhere in the row or the
// answer, and a host key that is not the known one is an error the run is told in words.
func TestTheBrokersSSHServerIsServedThroughTheGatewayAsAWriteTool(t *testing.T) {
	w, s := sshWorld(t, "rw")
	w.serve()
	w.allowLoopback()
	cs := w.session("hosts")
	if got := toolNames(t, cs); len(got) != 1 || got[0] != "run" {
		t.Fatalf("a rw run is offered %v, want run", got)
	}
	res, err := callTool(t, cs, "run", map[string]any{"host": s.addr, "user": "deploy", "command": "echo"})
	if err != nil || res.IsError || !strings.Contains(textOf(res), "hi") || !strings.Contains(textOf(res), "exit status: 0") {
		t.Fatalf("run: %v %+v", err, textOf(res))
	}
	if w.calls("run", "ok") != "1" || w.q(`(SELECT class FROM ao.tool_calls WHERE run_id=$1 AND tool='run')`, w.runID) != "write" {
		t.Fatalf("the call is one ok write row: %s", w.q(`(SELECT string_agg(status||'/'||class, ',') FROM ao.tool_calls WHERE run_id=$1 AND tool='run')`, w.runID))
	}
	if n := w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND (args_redacted::text LIKE '%PRIVATE KEY%' OR coalesce(refusal,'') LIKE '%PRIVATE KEY%'))`, w.runID); n != "0" {
		t.Fatalf("the key is in %s tool_calls rows", n)
	}
	// the use is audited with the run, and the credential shows when it was last used; never the value
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used' AND run_id=$1 AND summary LIKE '%credentials/ops-key/private_key%ssh as deploy to %' AND summary NOT LIKE '%PRIVATE KEY%')`, w.runID); n != "1" {
		t.Fatalf("secret.used rows for the SSH key: %s, want 1", n)
	}
	if by := w.q(`(SELECT last_used_by FROM ao.secret_refs WHERE name='credentials/ops-key/private_key')`); !strings.Contains(by, "the broker") {
		t.Fatalf("last used by %q", by)
	}
	// a host that is not in known_hosts: told in words, recorded as an error, nothing run on it
	before := len(s.ran)
	res, err = callTool(t, cs, "run", map[string]any{"host": "127.0.0.1:9", "user": "deploy", "command": "echo"})
	if err != nil || !res.IsError || strings.Contains(textOf(res), "PRIVATE KEY") || w.calls("run", "error") != "1" || len(s.ran) != before {
		t.Fatalf("an unknown host: %v %v %q", err, res.IsError, textOf(res))
	}
}

func TestAReadOnlyRunIsNotOfferedTheSSHServersRunTool(t *testing.T) {
	w, s := sshWorld(t, "ro")
	w.serve()
	if res, err := w.b.CheckServer(context.Background(), "hosts", ""); err != nil || len(res.Tools) != 1 || res.Tools[0] != "run" || res.Problem != "" {
		t.Fatalf("the owner's check of the SSH server: %+v %v", res, err)
	}
	cs := w.session("hosts")
	if got := toolNames(t, cs); len(got) != 0 {
		t.Fatalf("a ro run is offered %v, want nothing: run is a write tool", got)
	}
	if res, err := callTool(t, cs, "run", map[string]any{"host": s.addr, "user": "deploy", "command": "echo"}); err == nil && !res.IsError {
		t.Fatal("a read-only run ran a command")
	}
	if len(s.ran) != 0 {
		t.Fatalf("the server ran %v for a read-only run", s.ran)
	}
}

// The bounds come from the Limits page rows, read for each call; the never list holds the target host too.
func TestTheSSHServerReadsItsBoundsFromTheLimitsRowsAndHoldsTheHostToTheNeverList(t *testing.T) {
	w, s := sshWorld(t, "rw")
	w.serve()
	w.allowLoopback()
	cs := w.session("hosts")
	if _, err := w.pool.Exec(context.Background(), `UPDATE ao.settings SET value='1' WHERE key='ssh_output_kib'`); err != nil {
		t.Fatal(err)
	}
	res, err := callTool(t, cs, "run", map[string]any{"host": s.addr, "user": "deploy", "command": "big"})
	if err != nil || !strings.Contains(textOf(res), "wrote more than 1024 bytes") {
		t.Fatalf("a 1 KiB bound: %v %q", err, textOf(res)[:min(len(textOf(res)), 200)])
	}
	if _, err := w.pool.Exec(context.Background(), `UPDATE ao.settings SET value='["127.0.0.1"]' WHERE key='egress_never_hosts'`); err != nil {
		t.Fatal(err)
	}
	before := len(s.ran)
	res, err = callTool(t, cs, "run", map[string]any{"host": s.addr, "user": "deploy", "command": "echo"})
	if err != nil || !res.IsError || !strings.Contains(textOf(res), "never list") || len(s.ran) != before {
		t.Fatalf("a never-listed host: %v %q", err, textOf(res))
	}
}

// With no private-ok.conf the box's own SSH server is refused too, before any key is read, and nothing is run.
func TestTheSSHServerRefusesAPrivateTargetWithoutTheOperatorsFile(t *testing.T) {
	w, s := sshWorld(t, "rw")
	w.serve()
	w.b.SSHPrivateOKFile = filepath.Join(t.TempDir(), "none")
	cs := w.session("hosts")
	res, err := callTool(t, cs, "run", map[string]any{"host": s.addr, "user": "deploy", "command": "echo"})
	if err != nil || !res.IsError || !strings.Contains(textOf(res), "private-ok.conf") || len(s.ran) != 0 || len(s.users) != 0 {
		t.Fatalf("a loopback target: %v %q (ran %v)", err, textOf(res), s.ran)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used' AND summary LIKE '%private_key%')`); n != "0" {
		t.Fatalf("the key was used (%s history rows) for a refused target", n)
	}
}
