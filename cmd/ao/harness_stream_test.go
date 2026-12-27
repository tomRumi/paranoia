package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The harness's own readers of the CLI's stream (harness/claude/stream.sh, harness/lib/common.sh), on streams recorded from claude 2.1.311 and cut to the fields they read.
func readStream(t *testing.T, stream, stderr string) (errText string, unknown bool, report map[string]any) {
	t.Helper()
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " is not installed")
		}
	}
	d := t.TempDir()
	raw, errf := filepath.Join(d, "stream.jsonl"), filepath.Join(d, "err.txt")
	os.WriteFile(raw, []byte(stream), 0o644)
	os.WriteFile(errf, []byte(stderr), 0o644)
	sh := func(script string) string {
		c := exec.Command("bash", "-c", `. ../../harness/lib/common.sh; . ../../harness/claude/stream.sh; `+script)
		c.Env = append(os.Environ(), "RAW="+raw, "ERRF="+errf)
		out, err := c.Output()
		if err != nil {
			t.Fatalf("%s: %v", script, err)
		}
		return string(out)
	}
	errText = sh(`printf %s "$(err_text)"`)
	unknown = sh(`model_unknown && echo -n yes || true`) == "yes"
	if err := json.Unmarshal([]byte(sh(`report_json end_turn done claude-opus-5-6 "" 1`)), &report); err != nil {
		t.Fatal(err)
	}
	return errText, unknown, report
}

// A run on a model newer than the CLI's own list ends ok: the CLI's notice on stderr beside a good result is not an error.
func TestAnUnrecognisedModelNoticeIsNotAnError(t *testing.T) {
	errText, unknown, rep := readStream(t, `{"type":"system","subtype":"init","model":"claude-opus-5-6"}
{"type":"assistant","parent_tool_use_id":null,"message":{"model":"claude-opus-5-6","content":[{"type":"text","text":"ok"}]}}
{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"model":"claude-haiku-4-5","content":[{"type":"text","text":"sub"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"ok","usage":{"input_tokens":1,"output_tokens":1}}
`, "unrecognized_model: claude-opus-5-6 is not a model this version knows\n")
	if errText != "" || unknown {
		t.Fatalf("error text %q, unknown %v", errText, unknown)
	}
	if rep["answered_model"] != "claude-opus-5-6" || rep["model"] != "claude-opus-5-6" || rep["stop_reason"] != "end_turn" {
		t.Fatalf("report: %v (the subagent's model is not the run's answer)", rep)
	}
}

func TestTheModelThatAnsweredIsTheStreams(t *testing.T) {
	_, _, rep := readStream(t, `{"type":"assistant","parent_tool_use_id":null,"message":{"model":"claude-opus-5-5-20260101","content":[]}}
{"type":"result","subtype":"success","is_error":false,"result":"ok"}
`, "")
	if rep["answered_model"] != "claude-opus-5-5-20260101" {
		t.Fatalf("report: %v", rep)
	}
}

func TestAModelTheProviderDoesNotKnowIsSaidSo(t *testing.T) {
	errText, unknown, rep := readStream(t, `{"type":"system","subtype":"init","model":"claude-opus-9"}
{"type":"assistant","parent_tool_use_id":null,"error":"model_not_found","message":{"model":"<synthetic>","content":[{"type":"text","text":"There's an issue with the selected model (claude-opus-9)."}]}}
{"type":"result","subtype":"success","is_error":true,"api_error_status":404,"result":"There's an issue with the selected model (claude-opus-9)."}
`, "")
	if errText == "" || !unknown {
		t.Fatalf("error text %q, unknown %v", errText, unknown)
	}
	if _, has := rep["answered_model"]; has {
		t.Fatalf("no model answered: %v", rep)
	}
	// a subagent's unknown model, and the words in a tool result, leave the run's own model alone
	_, unknown, _ = readStream(t, `{"type":"assistant","parent_tool_use_id":"toolu_1","error":"model_not_found","message":{"model":"<synthetic>","content":[]}}
{"type":"user","message":{"content":[{"type":"tool_result","content":"model_not_found"}]}}
{"type":"assistant","parent_tool_use_id":null,"message":{"model":"claude-opus-5-6","content":[]}}
{"type":"result","subtype":"success","is_error":false,"result":"ok"}
`, "")
	if unknown {
		t.Fatal("a subagent's error counted as the run's")
	}
}

// PAR-58: the counts of a run, on streams recorded from claude 2.1.311 against a local server (background work and a subagent: two result events, 410 output tokens served in 4 calls)
// and cut to the fields the glue reads. `before` is what the CLI's session file held when the run started; "" is no session file.
func countStream(t *testing.T, stream, before string) string {
	t.Helper()
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " is not installed")
		}
	}
	d := t.TempDir()
	raw, session := filepath.Join(d, "stream.jsonl"), filepath.Join(d, "session.jsonl")
	os.WriteFile(raw, []byte(stream), 0o644)
	if before != "" {
		os.WriteFile(session, []byte(before), 0o644)
	}
	c := exec.Command("bash", "-c", `. ../../harness/claude/stream.sh; report_json end_turn done m "" 1 "$(cost_base "$SESSION")" | jq -c '[.input_tokens,.output_tokens,.cache_tokens,.model_calls]'`)
	c.Env = append(os.Environ(), "RAW="+raw, "SESSION="+session)
	out, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func usage(in, out, read, written int) string {
	return fmt.Sprintf(`{"inputTokens":%d,"outputTokens":%d,"cacheReadInputTokens":%d,"cacheCreationInputTokens":%d,"costUSD":0.1}`, in, out, read, written)
}

func TestTheCountsOfARunAreItsShareOfTheSession(t *testing.T) {
	msg := func(id, parent, model string) string {
		return `{"type":"assistant","parent_tool_use_id":` + parent + `,"message":{"id":"` + id + `","model":"` + model + `","content":[]}}` + "\n"
	}
	result := func(subtype, models string) string {
		return `{"type":"result","subtype":"` + subtype + `","usage":{"input_tokens":10,"output_tokens":104},"modelUsage":{` + models + `}}` + "\n"
	}
	stream := msg("msg_1", "null", "a") + msg("msg_1", "null", "a") + msg("msg_2", `"toolu_1"`, "b") +
		result("success", `"a":`+usage(20, 204, 2000, 200)+`,"b":`+usage(10, 102, 1000, 100)) +
		msg("msg_3", "null", "a") + msg("msg_4", "null", "a") + msg("x", "null", "<synthetic>") +
		result("success", `"a":`+usage(30, 308, 3000, 300)+`,"b":`+usage(10, 102, 1000, 100))
	saved := func(models string) string {
		return `{"type":"cost-state","modelUsage":{` + models + `}}` + "\n"
	}
	earlier := saved(`"a":`+usage(1, 1, 1, 1)) + `{"type":"user","message":{"content":"\"type\":\"cost-state\""}}` + "\n" + saved(`"a":`+usage(10, 100, 1000, 100))
	for _, c := range []struct{ name, stream, before, want string }{
		{"a new session, with a subagent and work in the background", stream, "", "[4440,410,4000,4]"},
		{"a resumed session: the last saved line is taken off", stream, earlier, "[3330,310,3000,4]"},
		{"a resumed session that saved nothing (its run was killed)", stream, `{"type":"user"}` + "\n", "[4440,410,4000,4]"},
		{"a run stopped at its turn cap has a result and counts", msg("msg_1", "null", "a") + result("error_max_turns", `"a":`+usage(10, 101, 1000, 100)), "", "[1110,101,1000,1]"},
		{"no result: unknown, not zero", msg("msg_1", "null", "a"), "", "[null,null,null,null]"},
		{"the saved line cannot be read", stream, `{"type":"cost-state","modelUsage":{"a":` + "\n", "[null,null,null,null]"},
		{"the saved line holds more than the result", stream, saved(`"a":` + usage(999, 999, 9999, 999)), "[null,null,null,null]"},
		{"a result without modelUsage", `{"type":"result","subtype":"success","usage":{"output_tokens":5}}` + "\n", "", "[null,null,null,null]"},
	} {
		if got := countStream(t, c.stream, c.before); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestAPiRunCountsItsAnswers(t *testing.T) {
	const script = `cmd="$(grep -E '^  jq -s --arg sid' "$RUN_SCRIPT")"; sid=s model=m capped= ended=end_turn last= SESSION_NOTE= turns_work=1 RAW="$IN"; eval "${cmd% > /outbox/*}" | jq -c '[.input_tokens,.output_tokens,.cache_tokens,.model_calls]'`
	answer := func(in, out, read, write int) string {
		return fmt.Sprintf(`{"type":"message_end","message":{"role":"assistant","usage":{"input":%d,"output":%d,"cacheRead":%d,"cacheWrite":%d}}}`, in, out, read, write) + "\n"
	}
	user := `{"type":"message_end","message":{"role":"user"}}` + "\n"
	if got := harnessJQ(t, "../../harness/pi/run", script, user+answer(10, 101, 1000, 100)+answer(20, 102, 2000, 0)+answer(0, 0, 0, 0)); got != "[3130,203,3000,2]" {
		t.Errorf("two answers and a failed one: %s", got)
	}
	if got := harnessJQ(t, "../../harness/pi/run", script, user+answer(0, 0, 0, 0)); got != "[null,null,null,null]" {
		t.Errorf("no answer: unknown, not zero: %s", got)
	}
}
