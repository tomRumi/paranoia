package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// R46 item 1 (b): the one start line a harness writes naming the instruction files its agent program loads by itself, each with its size, in the form the run page reads
// (web/screens/runs parseAutoload). Runs the real glue function under bash; a file that is not there is left out, none at all is "none".
func TestTheAutoloadLineNamesTheFilesThatAreThereWithTheirSizes(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Fatal("bash is not installed: the harness glue cannot be tested")
	}
	common, _ := filepath.Abs("../../harness/lib/common.sh")
	d := t.TempDir()
	a, b := filepath.Join(d, "CLAUDE.md"), filepath.Join(d, "AGENTS.md")
	os.WriteFile(a, []byte("hello"), 0o644)
	os.WriteFile(b, []byte("abc"), 0o644)
	line := func(files ...string) string {
		out, err := exec.Command("bash", append([]string{"-c", `. "$1"; shift; emit() { printf '%s|%s\n' "$1" "$2"; }; autoload_line "$@"`, "bash", common}, files...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if got, want := line(a, filepath.Join(d, "missing.md"), b), "sys|harness auto-load: "+a+" (5 bytes); "+b+" (3 bytes)"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := line(filepath.Join(d, "missing.md")); got != "sys|harness auto-load: none" {
		t.Fatalf("no file: %q", got)
	}
	for _, h := range []string{"claude", "pi"} {
		s, _ := os.ReadFile("../../harness/" + h + "/run")
		if at, start := strings.Index(string(s), "autoload_line "), strings.Index(string(s), `run_streamed "$RAW"`); at < 0 || start < at {
			t.Errorf("harness/%s/run writes the auto-load line before the agent program starts: %d %d", h, at, start)
		}
	}
}
