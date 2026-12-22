package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The Claude harness gives its subagents the model role.json names, else the run's own model (fn-models). Runs the real glue function from harness/lib/common.sh under bash and jq. A machine without
// them FAILS the test (the fast tier must prove it), it does not skip.
func TestSubagentModelEnvFromRoleJSON(t *testing.T) {
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatal(tool + " is not installed: the harness glue cannot be tested")
		}
	}
	common, _ := filepath.Abs("../../harness/lib/common.sh")
	probe := func(role string) string {
		f := filepath.Join(t.TempDir(), "role.json")
		os.WriteFile(f, []byte(role), 0o600)
		cmd := exec.Command("bash", "-c", `. "$1"; ROLE="$2"; subagent_model_env CLAUDE_CODE_SUBAGENT_MODEL run-model; echo "$CLAUDE_CODE_SUBAGENT_MODEL"`, "bash", common, f)
		cmd.Env = append(os.Environ(), "CLAUDE_CODE_SUBAGENT_MODEL=from-outside") // an outside value must never win
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got := probe(`{"model":"m1"}`); got != "run-model" {
		t.Fatalf("no subagent_model: subagents are pinned to the run's model, got %q", got)
	}
	if got := probe(`{"model":"m1","subagent_model":""}`); got != "run-model" {
		t.Fatalf("empty subagent_model: the run's model, got %q", got)
	}
	if got := probe(`{"model":"m1","subagent_model":"claude-haiku-4-5"}`); got != "claude-haiku-4-5" {
		t.Fatalf("a subagent_model is exported, got %q", got)
	}
}

// harness/claude/run really calls it, with the run's model as the default, before the CLI is started. (Starting the script itself needs /config, /state and a container; the box proof does that.)
func TestClaudeRunSetsTheSubagentModelBeforeTheCLIStarts(t *testing.T) {
	b, err := os.ReadFile("../../harness/claude/run")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	set := strings.Index(s, `subagent_model_env CLAUDE_CODE_SUBAGENT_MODEL "$model"`)
	start := strings.Index(s, `run_streamed "$RAW" "$FILTER" "$CC" -p "$prompt"`)
	model := strings.Index(s, `model="$(rj .model)"`)
	if model < 0 || set < model || start < set {
		t.Fatalf("order in harness/claude/run: model %d, subagent env %d, CLI start %d", model, set, start)
	}
}
