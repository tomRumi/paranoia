package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The jq programs of harness/claude/run and harness/pi/run, taken from the scripts themselves and run on their own.
// run is the harness's run script, which the shell reads as $RUN_SCRIPT.
func harnessJQ(t *testing.T, run, script, stdin string) string {
	t.Helper()
	for _, bin := range []string{"bash", "jq", "sed"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " is not installed")
		}
	}
	f := filepath.Join(t.TempDir(), "in.json")
	if err := os.WriteFile(f, []byte(stdin), 0o644); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("bash", "-c", `set -eu; `+script)
	c.Env = append(os.Environ(), "IN="+f, "RUN_SCRIPT="+run)
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v %s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

// The jq command of a harness's run script that writes mcp.json, writing to stdout.
const mcpJQ = `cmd="$(awk '/^  jq .*(tool_timeout_seconds|mcpServers)/{p=1} p{print} p&&/mcp\.json$/{exit}' "$RUN_SCRIPT")"; ROLE="$IN"; eval "${cmd% > *}" | jq -cS .`

func TestTheHarnessMCPFileCarriesTheRunsToolTimeout(t *testing.T) {
	role := func(timeout string) string {
		return `{` + timeout + `"mcp":[{"name":"site","url":"http://h/mcp/site","bearer_env":"K"},{"name":"browser","command":"pw"}]}`
	}
	runs := map[string]string{"claude": "../../harness/claude/run", "pi": "../../harness/pi/run"}
	for _, c := range []struct{ harness, timeout, want string }{
		// the CLI takes milliseconds, and cuts only HTTP servers
		{"claude", `"tool_timeout_seconds":1260,`, `{"mcpServers":{"browser":{"args":[],"command":"pw"},"site":{"headers":{"Authorization":"Bearer ${K}"},"timeout":1260000,"type":"http","url":"http://h/mcp/site"}}}`},
		{"claude", ``, `{"mcpServers":{"browser":{"args":[],"command":"pw"},"site":{"headers":{"Authorization":"Bearer ${K}"},"type":"http","url":"http://h/mcp/site"}}}`},
		// Pi takes seconds
		{"pi", `"tool_timeout_seconds":1260,`, `{"mcpServers":{"browser":{"args":[],"command":"pw","cwd":"/outbox","exposure":"direct","timeout":1260},"site":{"exposure":"direct","headers":{"Authorization":"Bearer ${K}"},"timeout":1260,"url":"http://h/mcp/site"}}}`},
		{"pi", ``, `{"mcpServers":{"browser":{"args":[],"command":"pw","cwd":"/outbox","exposure":"direct"},"site":{"exposure":"direct","headers":{"Authorization":"Bearer ${K}"},"url":"http://h/mcp/site"}}}`},
	} {
		if got := harnessJQ(t, runs[c.harness], mcpJQ, role(c.timeout)); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.harness, got, c.want)
		}
	}
}

// The run page's line of a failed Claude tool result names the tool that gave no answer, and still ends in " failed" (pkg/progress reads that).
func TestAToolCallPastItsLimitIsNamedInTheRunLog(t *testing.T) {
	const script = `eval "$(sed -n "/^FILTER='/,/)'\$/p" "$RUN_SCRIPT")"; jq -r "$FILTER | .text" "$IN"`
	result := func(isError, content string) string {
		return `{"type":"user","message":{"content":[{"type":"tool_result","is_error":` + isError + `,"content":` + content + `}]}}`
	}
	const late = `the tool update_page of the server site gave no answer within 25m0s: the outcome is UNKNOWN.`
	for _, c := range []struct{ in, want string }{
		{result("true", `[{"type":"text","text":"`+late+`"}]`), late + " -- result failed"},
		{result("true", `"`+late+`"`), late + " -- result failed"},
		{result("true", `"no such page"`), "result failed"},
		{result("false", `"the server gave no answer within a minute"`), "result ok"},
	} {
		if got := harnessJQ(t, "../../harness/claude/run", script, c.in); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}
