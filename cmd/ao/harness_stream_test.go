package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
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
