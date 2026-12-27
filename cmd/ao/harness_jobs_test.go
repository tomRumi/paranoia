package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// PAR-248: the CLI's list of background jobs becomes one line of the run's log at each change, and a helper's lines say they are a helper's. The stream is recorded from claude 2.1.311 (a stand-in
// model), cut to the fields the filter reads: a background command and a background helper start, the helper ends, the command is stopped with TaskStop.
func TestTheHarnessLogsTheBackgroundJobsAndMarksAHelpersLines(t *testing.T) {
	const script = `eval "$(sed -n "/^FILTER='/,/)'\$/p" "$RUN_SCRIPT")"; jq -r "$FILTER | .kind + \" \" + .text" "$IN"`
	const stream = `{"type":"assistant","parent_tool_use_id":null,"message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"sleep 60","run_in_background":true}}]}}
{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"bs3","task_type":"local_bash","description":"long build"}]}
{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"bs3","task_type":"local_bash","description":"long build"},{"task_id":"a0f","task_type":"local_agent","subagent_type":"general-purpose","description":"long helper"}]}
{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"sleep 30"}}]}}
{"type":"user","parent_tool_use_id":"toolu_1","message":{"content":[{"type":"tool_result","is_error":true,"content":"Blocked: standalone sleep 30."}]}}
{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"content":[{"type":"text","text":"helper done"}]}}
{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"bs3","task_type":"local_bash","description":"long build"}]}
{"type":"system","subtype":"background_tasks_changed","tasks":[]}
{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"amb","description":"watcher","ambient":true}]}
{"type":"system","subtype":"background_tasks_changed","tasks":[{"description":"a\n  b | c"},{"task_type":"local_bash"},{"description":"three"},{"description":"four"}]}
`
	want := strings.Join([]string{
		`tool Bash {"command":"sleep 60","run_in_background":true}`,
		"wait background jobs: 1 open: long build",
		"wait background jobs: 2 open: long build | long helper",
		`tool helper: Bash {"command":"sleep 30"}`,
		"tool helper: result failed",
		"llm helper: helper done",
		"wait background jobs: 1 open: long build",
		"wait background jobs: none open",
		"wait background jobs: none open",
		"wait background jobs: 4 open: a b ¦ c | local_bash | three",
	}, "\n")
	if got := harnessJQ(t, "../../harness/claude/run", script, stream); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// Without this the CLI stops a waiting helper after 10 minutes and ends the run's turn without waking the agent.
func TestTheHarnessLetsTheCLIWaitForItsBackgroundJobs(t *testing.T) {
	b, err := os.ReadFile("../../harness/claude/run")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "export ") && strings.Contains(l, " CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS=0 ") {
			return
		}
	}
	t.Error("harness/claude/run does not export CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS=0")
}

// harnessBox is the shipped claude harness with its fixed directories moved under a temporary one and cli in the CLI's place; it starts one wake and returns the process and the directory.
func harnessBox(t *testing.T, cli string) (*exec.Cmd, string) {
	t.Helper()
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " is not installed")
		}
	}
	d := t.TempDir()
	for _, dir := range []string{"h", "outbox", "state/tmp", "work", "config", "inbox", "secrets"} {
		if err := os.MkdirAll(filepath.Join(d, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	move := strings.NewReplacer("/run/factory", d+"/nosock", "/outbox", d+"/outbox", "/state", d+"/state", "/config", d+"/config", "/inbox", d+"/inbox", " /work", " "+d+"/work")
	for from, to := range map[string]string{"../../harness/claude/run": "run", "../../harness/claude/stream.sh": "stream.sh", "../../harness/lib/common.sh": "lib.sh"} {
		b, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "h", to), []byte(move.Replace(string(b))), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"h/claude": cli, "config/role.json": `{"model":"m"}`, "inbox/msg.json": `{"card":"X-1","project":"p","status":"build","text":"go"}`} {
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	c := exec.Command("bash", filepath.Join(d, "h", "run"), "start", filepath.Join(d, "inbox", "msg.json"))
	c.Env = append(os.Environ(), "ANTHROPIC_API_KEY=dummy-key-for-the-box", "FACTORY_SECRETS_DIR="+d+"/secrets", "FACTORY_SECRET_ENV=")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Process.Kill() })
	return c, d
}

// PAR-248: the app stops a run whose result is in and that only waits for a job. Its report (turns, tokens), what it received and its answer are left as by a run that ends by itself.
func TestAHarnessStoppedAfterItsTurnEndedLeavesItsReport(t *testing.T) {
	const cli = `#!/bin/bash
trap 'kill $S; exit 143' TERM
echo '{"type":"system","subtype":"init","session_id":"s","skills":["sw-dev"],"mcp_servers":[{"name":"factory"}]}'
echo '{"type":"assistant","parent_tool_use_id":null,"message":{"id":"msg1","model":"m","content":[{"type":"text","text":"The result is in."}]}}'
echo '{"type":"result","subtype":"success","is_error":false,"result":"The result is in.","num_turns":2,"session_id":"s","modelUsage":{"m":{"inputTokens":5,"outputTokens":7,"cacheReadInputTokens":0,"cacheCreationInputTokens":0}}}'
sleep 60 >/dev/null 2>&1 & S=$!
wait $S
`
	c, d := harnessBox(t, cli)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if b, _ := os.ReadFile(filepath.Join(d, "outbox", "events.jsonl")); strings.Contains(string(b), `"step_end"`) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the turn did not end")
		}
	}
	if err := c.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	c.Wait()
	if code := c.ProcessState.ExitCode(); code != 143 {
		t.Errorf("exit %d, want 143", code)
	}
	read := func(glob string) string {
		m, _ := filepath.Glob(filepath.Join(d, "outbox", glob))
		if len(m) != 1 {
			t.Errorf("%s: %d files, want one", glob, len(m))
			return ""
		}
		b, _ := os.ReadFile(m[0])
		return string(b)
	}
	for file, want := range map[string]string{"result.json": `"output_tokens": 7`, "received.json": `"sw-dev"`, "turn-*.txt": "The result is in.", "export/manifest.json": "transcript_md_sha256"} {
		if got := read(file); !strings.Contains(got, want) {
			t.Errorf("%s does not hold %s: %q", file, want, got)
		}
	}
}
