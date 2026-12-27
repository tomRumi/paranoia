package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// What the agent is told when it is woken (harness/lib/common.sh wake_prompt, used by the claude and pi glue): a chat turn (msg.json "kind":"chat", the run's own ao.runs.kind) gets the
// owner's message exactly, as if they had typed it into the CLI; a card run and a check keep the card line in front of the text. Runs the real function under bash and jq.
func TestWakePromptIsThePlainMessageInAChat(t *testing.T) {
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatal(tool + " is not installed: the harness glue cannot be tested")
		}
	}
	common, _ := filepath.Abs("../../harness/lib/common.sh")
	prompt := func(msg string) string {
		f := filepath.Join(t.TempDir(), "msg.json")
		os.WriteFile(f, []byte(msg), 0o600)
		out, err := exec.Command("bash", "-c", `. "$1"; p="$(wake_prompt "$2")"; printf %s "$p"`, "bash", common, f).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	const text = "Card X-1 in project p, status Build.\nhow are you? \"quoted\" $HOME `ls`"
	if got := prompt(`{"card":"","project":"","status":"","kind":"chat","text":` + jsonString(text) + `}`); got != text {
		t.Errorf("a chat turn is told the owner's message exactly:\n got %q\nwant %q", got, text)
	}
	card := `{"card":"P-7","project":"demo","status":"Build","kind":"step","text":"Card P-7 entered Build."}`
	want := "Card P-7 in project demo, status Build.\nCard P-7 entered Build."
	if got := prompt(card); got != want {
		t.Errorf("a card run keeps the card line:\n got %q\nwant %q", got, want)
	}
	if got := prompt(strings.Replace(card, `"kind":"step",`, `"kind":"check",`, 1)); got != want {
		t.Errorf("a check keeps the card line:\n got %q\nwant %q", got, want)
	}
	if got := prompt(strings.Replace(card, `"kind":"step",`, ``, 1)); got != want {
		t.Errorf("a message with no kind (an older render) keeps the card line:\n got %q\nwant %q", got, want)
	}
}

// Both real harnesses build their prompt through that one function.
func TestClaudeAndPiBuildTheirPromptWithWakePrompt(t *testing.T) {
	for _, h := range []string{"claude", "pi"} {
		b, err := os.ReadFile("../../harness/" + h + "/run")
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		if !strings.Contains(s, `prompt="$(wake_prompt "$arg")"`) || strings.Contains(s, `prompt="Card `) {
			t.Errorf("harness/%s/run builds its own prompt instead of wake_prompt", h)
		}
	}
}

func jsonString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + r.Replace(s) + `"`
}

// PAR-232: a memory merge message is longer than one argument of a program can be. The harness then gives it on stdin, whole, and removes its file; a short one stays an argument.
func TestALongPromptReachesTheAgentProgramOnStdin(t *testing.T) {
	common, _ := filepath.Abs("../../harness/lib/common.sh")
	for _, c := range []struct {
		n     int
		stdin bool
	}{{100, false}, {200_000, true}} {
		dir := t.TempDir()
		script := `. "$1"; export ASK_DIR="$2"; prompt="$(head -c "$3" /dev/zero | tr '\0' x)"
ask_with "$prompt"; [ "${#ASK[@]}" = 0 ] && echo stdin || echo argument
sh -c 'cat | wc -c; for a in "$@"; do echo ${#a}; done' sh ${ASK[@]+"${ASK[@]}"} < "${STDIN:-/dev/null}"`
		out, err := exec.Command("bash", "-c", script, "bash", common, dir, fmt.Sprint(c.n)).CombinedOutput()
		if err != nil {
			t.Fatalf("%d bytes: %v: %s", c.n, err, out)
		}
		want := fmt.Sprintf("argument 0 %d", c.n)
		if c.stdin {
			want = fmt.Sprintf("stdin %d", c.n)
		}
		if got := strings.Join(strings.Fields(string(out)), " "); got != want {
			t.Errorf("%d bytes: %q, want %q", c.n, got, want)
		}
	}
}
