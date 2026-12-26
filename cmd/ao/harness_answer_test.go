package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The turn file holds the whole answer: what was written before and after a tool call, with a short remark set apart as a quote.
// The test runs each harness's own selection line over a recorded stream, so the stream shape and the joining are both covered.
func TestHarnessTurnFileHoldsTheWholeAnswer(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed") // the Go image of a card's check has none; the merge gates have it
	}
	common, _ := filepath.Abs("../../harness/lib/common.sh")
	claude := func(blocks ...string) string {
		return `{"type":"assistant","parent_tool_use_id":null,"message":{"content":[` + strings.Join(blocks, ",") + `]}}` + "\n"
	}
	pi := func(blocks ...string) string {
		return `{"type":"message_end","message":{"role":"assistant","stopReason":"stop","content":[` + strings.Join(blocks, ",") + `]}}` + "\n"
	}
	text := func(s string) string { return `{"type":"text","text":"` + s + `"}` }
	for _, h := range []struct {
		name, tool string
		line       func(...string) string
		noise      string // lines that are not part of the answer
	}{
		{"claude", `{"type":"tool_use"}`, claude,
			`{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"content":[{"type":"text","text":"SUBAGENT"}]}}` + "\n" +
				`{"type":"assistant","parent_tool_use_id":null,"error":"overloaded","message":{"content":[{"type":"text","text":"FAILED"}]}}` + "\n"},
		{"pi", `{"type":"toolCall"}`, pi,
			`{"type":"message_end","message":{"role":"assistant","stopReason":"error","content":[{"type":"text","text":"FAILED"}]}}` + "\n"},
	} {
		src, err := os.ReadFile("../../harness/" + h.name + "/run")
		if err != nil {
			t.Fatal(err)
		}
		sel := regexp.MustCompile(`whole="\$\(jq -s .*\| answer_text\)"`).FindString(string(src))
		if sel == "" {
			t.Fatalf("%s: the turn file is not built from answer_text", h.name)
		}
		answer := func(stream string) string {
			raw := filepath.Join(t.TempDir(), "raw.jsonl")
			os.WriteFile(raw, []byte(stream), 0o600)
			out, err := exec.Command("bash", "-c", `. "$1"; RAW="$2"; `+sel+`; printf %s "$whole"`, "bash", common, raw).CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v: %s", h.name, err, out)
			}
			return string(out)
		}
		long := strings.Repeat("x", 300)
		for _, c := range []struct{ name, stream, want string }{
			{"text, tool, text", h.line(text("# Part one"), h.tool) + h.noise + h.line(text("Part two.")), "# Part one\n\nPart two."},
			{"a remark is quoted", h.line(text("Let me look."), h.tool) + h.line(text("It is 4.")), "> Let me look.\n\nIt is 4."},
			{"a long part is no remark", h.line(text(long), h.tool) + h.line(text("End.")), long + "\n\nEnd."},
			{"remarks only", h.line(text("Let me look."), h.tool), "> Let me look.\n\n(The agent ended this turn without a final answer.)"},
			{"a finished answer, then a last tool call", h.line(text("# It is 4."), h.tool), "# It is 4."},
			{"a long answer after a remark, then a tool", h.line(text("Let me look."), h.tool) + h.line(text(long), h.tool), "> Let me look.\n\n" + long},
			{"no text at all", h.line(h.tool), ""},
		} {
			if got := answer(c.stream); got != c.want {
				t.Errorf("%s, %s: got %q, want %q", h.name, c.name, got, c.want)
			}
		}
		big := strings.Repeat("y", 200000)
		got := answer(h.line(text("FIRST"+big), h.tool) + h.line(text(big+"LAST")))
		if !strings.HasPrefix(got, "(Earlier parts") || !strings.HasSuffix(got, "LAST") || len(got) > 256<<10 {
			t.Errorf("%s: a too long answer keeps its end and says so: %d bytes, starts %.60q", h.name, len(got), got)
		}
	}
}
