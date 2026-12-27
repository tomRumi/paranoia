package broker

// An SSH server held to a list of allowed commands (PAR-222). Run: testdb go test ./pkg/broker/ -run AllowedCommands -v

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"agent_orchestrator/pkg/domain/integrations"
)

var testList = []string{
	"echo",
	"printf %s {text}",
	"cat {file under /var/log}",
	"mysql -e {database query}",
	"systemctl status {one of nginx, worker-pool} {number}",
}

func (w *world) listCommands(lines ...string) {
	w.t.Helper()
	w.exec(w.t, `UPDATE ao.mcp_servers SET url=$1, ssh_commands=$2 WHERE name='hosts'`, integrations.BuiltinSSHListed, lines)
}

var refusedCommands = []struct{ command, why string }{
	{"echo; id", "a semicolon outside quotes"},
	{"echo | id", "a pipe outside quotes"},
	{"echo && id", "an & outside quotes"},
	{"echo $(id)", "a $ outside quotes"},
	{"echo `id`", "a backtick outside quotes"},
	{`printf %s "$(id)"`, "inside double quotes"},
	{"printf %s \"`id`\"", "inside double quotes"},
	{"echo\nid", "a line break"},
	{"echo > /tmp/x", "a redirect outside quotes"},
	{"echo -n", "takes 0 arguments"},
	{"printf %s -v", "may not begin with -"},
	{"cat /var/log/../../etc/shadow", "may not have .."},
	{"cat /etc/passwd", "a file under /var/log"},
	{"cat /var/logs/x", "a file under /var/log"},
	{`mysql -e 'select 1 \! id'`, "backslash"},
	{"mysql -e 'system id'", "query beginning"},
	{"mysql -e 'source /tmp/x'", "query beginning"},
	{"mysql -e 'selectsystem id'", "query beginning"},
	{"mysql -e 'select 1; drop table t'", "one query only"},
	{"systemctl status sshd 1", "one of nginx, worker-pool"},
	{"systemctl status nginx ١", "digits only"},
	{"id", "no allowed command starts with"},
	{"FOO=1 echo", "no allowed command starts with"},
}

// A refused command reaches nothing: not the vault, not the connection, not the server; a second time the same, asked of the SSH server itself behind the gateway.
func TestAllowedCommandsRefuseBeforeTheVaultAndTheConnection(t *testing.T) {
	w, s := sshWorld(t, "rw")
	w.listCommands(testList...)
	w.serve()
	w.allowLoopback()
	cs := w.session("hosts")
	w.b.mu.Lock()
	sg := w.b.runs[w.key].gateway("hosts").sg
	w.b.mu.Unlock()
	w.bao.mu.Lock()
	w.bao.failReads = true // a call that got as far as the key would say the credential has none
	w.bao.mu.Unlock()
	w.b.Vault.Forget("agent_orchestrator", "credentials/ops-key")
	for i, c := range refusedCommands {
		args := map[string]any{"host": s.addr, "user": "deploy", "command": c.command}
		res, err := callTool(t, cs, "run", args)
		if err != nil || !res.IsError || !strings.HasPrefix(textOf(res), "Refused: ") || !strings.Contains(textOf(res), c.why) || !strings.Contains(textOf(res), "cat {file under /var/log}") {
			t.Fatalf("%q: want refused with %q and the list, got %v %q", c.command, c.why, err, textOf(res))
		}
		raw, _ := json.Marshal(args)
		behind := w.b.sshCall(context.Background(), sg, w.runID, raw)
		if !behind.IsError || behind.Meta[sshOutcome] != sshRefused || !strings.Contains(textOf(behind), c.why) {
			t.Fatalf("%q at the SSH server: %q", c.command, textOf(behind))
		}
		if n := w.calls("run", "refused"); n != strconv.Itoa(i+1) {
			t.Fatalf("%q: %s refused rows, want %d", c.command, n, i+1)
		}
	}
	if s.conns.Load() != 0 || len(s.ran) != 0 {
		t.Fatalf("refused commands reached the server: %d connections, ran %v", s.conns.Load(), s.ran)
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used' AND run_id=$1)`, w.runID); n != "0" {
		t.Fatalf("%s uses of a secret for refused commands", n)
	}
}

// What passes is sent with every word quoted, so sh, bash and dash hand the program the same words and run nothing else.
func TestAllowedCommandsArriveAsPlainWordsInRealShells(t *testing.T) {
	for _, c := range []struct{ line, command, arg string }{
		{"printf %s {text}", `printf %s 'a; touch pwn'`, "a; touch pwn"},
		{"printf %s {text}", `printf %s 'x $(touch pwn) ` + "`touch pwn`" + `'`, "x $(touch pwn) `touch pwn`"},
		{"printf %s {text}", `printf %s it\'s\ \|\ \>pwn`, "it's | >pwn"},
		{"printf %s {text}", `printf %s "a \" b \\ c \n"`, `a " b \ c \n`},
		{"printf %s {text}", `printf %s ''`, ""},
		{"printf %s {text}", `printf %s '*'`, "*"},
		{"printf %s {database query}", `printf %s "select 'a' from t;"`, "select 'a' from t;"},
		{"printf %s {file under /var/log}", `printf %s '/var/log/a b'`, "/var/log/a b"},
	} {
		send, err := integrations.MatchCommand([]string{c.line}, c.command)
		if err != nil {
			t.Fatalf("%q: %v", c.command, err)
		}
		for _, shell := range []string{"sh", "bash", "dash"} {
			dir := t.TempDir()
			cmd := exec.Command(shell, "-c", send)
			cmd.Dir = dir
			out, err := cmd.Output()
			if err != nil || string(out) != c.arg {
				t.Fatalf("%s -c %q: %q %v, want %q", shell, send, out, err, c.arg)
			}
			if made, _ := os.ReadDir(dir); len(made) != 0 {
				t.Fatalf("%s -c %q made %s", shell, send, filepath.Join(dir, made[0].Name()))
			}
		}
	}
}

// A read-only run of a read-only credential: once the owner has classed `run` read it gets the listed commands and no others, a change of the list counts for its next call, and the
// class stays as it is.
func TestAllowedCommandsForAReadOnlyRunCountFromTheNextCall(t *testing.T) {
	w, s := sshWorld(t, "ro")
	w.bao.set("agent_orchestrator", "credentials/ops-ro-key", map[string]any{"private_key": string(s.clientPK), "known_hosts": string(s.knownHosts())})
	w.exec(t, `INSERT INTO ao.secret_refs(name, bao_path, bao_field, kind) VALUES ('credentials/ops-ro-key/private_key','agent_orchestrator/credentials/ops-ro-key','private_key','broker')`)
	w.exec(t, `UPDATE ao.mcp_servers SET ro_strategy='source_credential', ro_secret_ref_id=(SELECT id FROM ao.secret_refs WHERE name='credentials/ops-ro-key/private_key') WHERE name='hosts'`)
	w.listCommands("echo")
	w.serve()
	w.allowLoopback()
	if _, err := w.b.CheckServer(context.Background(), "hosts", ""); err != nil {
		t.Fatal(err)
	}
	w.exec(t, `UPDATE ao.mcp_tools SET class='read' WHERE name='run'`)
	w.restart()
	w.allowLoopback()
	cs := w.session("hosts")
	described := func() string {
		res, err := cs.ListTools(context.Background(), nil)
		if err != nil || len(res.Tools) != 1 {
			t.Fatalf("tools: %v %+v", err, res)
		}
		return res.Tools[0].Description
	}
	run := func(command string) (bool, string) {
		res, err := callTool(t, cs, "run", map[string]any{"host": s.addr, "user": "deploy", "command": command})
		if err != nil {
			t.Fatal(err)
		}
		return !res.IsError, textOf(res)
	}
	if d := described(); !strings.Contains(d, "\n- echo") {
		t.Fatalf("the description: %q", d)
	}
	if ok, said := run("echo"); !ok || !strings.Contains(said, "hi") {
		t.Fatalf("the allowed command: %q", said)
	}
	if ok, said := run("exit3"); ok || !strings.HasPrefix(said, "Refused: ") {
		t.Fatalf("another command: %q", said)
	}
	if w.calls("run", "ok") != "1" || w.calls("run", "refused") != "1" {
		t.Fatalf("one allowed and one refused: ok %s refused %s", w.calls("run", "ok"), w.calls("run", "refused"))
	}
	if n := w.q(`(SELECT count(*) FROM ao.history WHERE action='secret.used' AND run_id=$1 AND summary LIKE '%credentials/ops-ro-key/%')`, w.runID); n != "1" {
		t.Fatalf("uses of the read-only key: %s", n)
	}

	w.listCommands("exit3")
	if d := described(); !strings.Contains(d, "\n- exit3") || strings.Contains(d, "\n- echo") {
		t.Fatalf("the description after the change: %q", d)
	}
	if ok, said := run("echo"); ok || !strings.HasPrefix(said, "Refused: ") {
		t.Fatalf("the command taken off the list: %q", said)
	}
	if ok, said := run("exit3"); !strings.Contains(said, "exit status") || ok && !strings.Contains(said, "exit status: 0") {
		t.Fatalf("the command put on the list was not sent: %q", said)
	}
	if got := s.ran[len(s.ran)-1]; got != "'exit3'" {
		t.Fatalf("sent %q", got)
	}
	if c := w.q(`(SELECT class FROM ao.mcp_tools WHERE name='run')`); c != "read" {
		t.Fatalf("the class is %s", c)
	}
}

// A held call is checked when it is held and again at "Do it".
func TestAllowedCommandsRefuseAHeldCallAtDoIt(t *testing.T) {
	w, s := sshWorld(t, "rw")
	w.listCommands("echo")
	chat := attendedChat(t, w)
	w.serve()
	w.allowLoopback()
	w.session("hosts")
	args := func(c string) string {
		return `{"host":"` + s.addr + `","user":"deploy","command":"` + c + `"}`
	}
	if res := hold(t, w, "hosts", "run", args("id")); !res.IsError || !strings.HasPrefix(textOf(res), "Refused: ") {
		t.Fatalf("a refused command must not be held: %q", textOf(res))
	}
	if n := w.q(`(SELECT count(*) FROM ao.proposals WHERE chat_id=$1)`, chat); n != "0" {
		t.Fatalf("%s held calls", n)
	}
	if res := hold(t, w, "hosts", "run", args("echo")); res.IsError {
		t.Fatalf("held: %q", textOf(res))
	}
	w.listCommands("uptime")
	out, err := w.b.RunProposal(context.Background(), claim(t, w))
	if err == nil || !strings.HasPrefix(err.Error(), "Refused: ") {
		t.Fatalf("Do it after the list changed: %q %v", out, err)
	}
	rows := w.q(`(SELECT string_agg(status||' '||coalesce(refusal,''), ' // ' ORDER BY id) FROM ao.tool_calls WHERE run_id=$1 AND tool='run')`, w.runID)
	if s.conns.Load() != 0 || w.q(`(SELECT count(*) FROM ao.tool_calls WHERE run_id=$1 AND tool='run' AND status='refused' AND refusal LIKE 'Refused: %')`, w.runID) != "2" {
		t.Fatalf("%d connections; rows %s", s.conns.Load(), rows)
	}
}

// In a chat session a refused command says so before the owner is asked for anything.
func TestAllowedCommandsRefuseInASessionBeforeAccessIsAsked(t *testing.T) {
	w, s := sshWorld(t, "rw")
	w.listCommands("echo")
	aboutDemo(t, w)
	w.serve()
	w.allowLoopback()
	res, err := callTool(t, w.session("hosts"), "run", map[string]any{"host": s.addr, "user": "deploy", "command": "id"})
	if err != nil || !res.IsError || !strings.HasPrefix(textOf(res), "Refused: ") || strings.Contains(textOf(res), "request_access") {
		t.Fatalf("%v %+v", err, res)
	}
	row := w.q(`(SELECT string_agg(status||' | '||(args_redacted->>'command')||' | '||refusal, ' // ') FROM ao.tool_calls WHERE run_id=$1 AND tool='run')`, w.runID)
	if !strings.HasPrefix(row, `refused | id | Refused: no allowed command starts with "id"`) || strings.Contains(row, " // ") {
		t.Fatalf("the row: %q", row)
	}
	if n := w.q(`(SELECT count(*) FROM ao.proposals)`); n != "0" {
		t.Fatalf("%s access requests or held calls", n)
	}
}

// A secret of the run in a refused command is in neither stored column, also one that quoting would change.
func TestAllowedCommandsKeepASecretOutOfTheRefusedRow(t *testing.T) {
	for _, secret := range []string{"plain-SECRET-0815", `odd"SEC\RET-0815`, "geheim-ü\u00a0SECRET-0815"} {
		t.Run(secret, func(t *testing.T) {
			w, s := sshWorld(t, "rw")
			w.bao.set("agent_orchestrator", "ci/up", map[string]any{"value": secret})
			w.listCommands("echo {number}")
			w.serve()
			w.allowLoopback()
			cs := w.session("hosts")
			for _, command := range []string{"echo '" + secret + "'", "'" + secret + "' x"} {
				res, err := callTool(t, cs, "run", map[string]any{"host": s.addr, "user": "deploy", "command": command})
				if err != nil || !res.IsError {
					t.Fatalf("%v %+v", err, res)
				}
			}
			row := w.q(`(SELECT string_agg((args_redacted->>'command')||' | '||refusal, ' // ' ORDER BY id) FROM ao.tool_calls WHERE run_id=$1 AND tool='run')`, w.runID)
			if strings.Contains(row, "SEC") || !strings.Contains(row, `argument 1 ("[redacted]")`) || !strings.Contains(row, `starts with "[redacted]"`) {
				t.Fatalf("the rows: %q", row)
			}
		})
	}
}

// Another server's answer that carries the broker's own "refused" mark is not believed: it was sent, so it is an error.
func TestAllowedCommandsMarkIsBelievedOnlyFromTheBrokersServer(t *testing.T) {
	w := newWorld(t, opts{mode: "rw"})
	w.up.mark.Store(sshRefused)
	w.serve()
	if res, err := callTool(t, w.session("site"), "update_page", map[string]any{"v": "x"}); err != nil || !res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if w.calls("update_page", "error") != "1" || w.calls("update_page", "refused") != "0" {
		t.Fatalf("the direct call: %s", w.q(`(SELECT string_agg(status, ',') FROM ao.tool_calls WHERE run_id=$1)`, w.runID))
	}
	attendedChat(t, w)
	w.restart()
	w.session("site")
	if res := hold(t, w, "site", "update_page", `{"v":"y"}`); res.IsError {
		t.Fatalf("held: %q", textOf(res))
	}
	if _, err := w.b.RunProposal(context.Background(), claim(t, w)); err == nil {
		t.Fatal("an error answer")
	}
	if last := w.q(`(SELECT status FROM ao.tool_calls WHERE run_id=$1 ORDER BY id DESC LIMIT 1)`, w.runID); last != "error" {
		t.Fatalf("the held call: %s", w.q(`(SELECT string_agg(status, ',') FROM ao.tool_calls WHERE run_id=$1)`, w.runID))
	}
}
