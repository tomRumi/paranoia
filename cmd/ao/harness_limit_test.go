package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func harnessSh(t *testing.T, stream, script string, arg string) string {
	t.Helper()
	for _, bin := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " is not installed")
		}
	}
	d := t.TempDir()
	raw := filepath.Join(d, "stream.jsonl")
	os.WriteFile(raw, []byte(stream), 0o644)
	c := exec.Command("bash", "-c", `. ../../harness/lib/common.sh; . ../../harness/claude/stream.sh; `+script, "sh", arg)
	c.Env = append(os.Environ(), "RAW="+raw, "ERRF="+raw+".err")
	out, err := c.Output()
	if err != nil {
		t.Fatalf("%s: %v", script, err)
	}
	return strings.TrimSpace(string(out))
}

// The limit texts are those of claude 2.1.311; err_text puts the result's subtype ("success") before them.
func TestTheExitTableKnowsAModelLimit(t *testing.T) {
	for text, want := range map[string][2]string{
		"success You've hit your session limit · resets 1:40am (UTC)":     {"12", "session limit"},
		"success You've hit your weekly limit · resets Dec 27, 1am (UTC)": {"12", "weekly limit"},
		"success You've hit your Opus limit · resets 3pm (UTC)":           {"12", "Opus limit"},
		"success You've hit your monthly spend limit.":                    {"12", "spend limit"},
		"success Claude AI usage limit reached|1798080000":                {"12", "usage limit"},
		"success You're out of usage credits. /model to switch models.":   {"12", "usage limit"},
		"success You've reached your Fable limit.":                        {"12", "usage limit"},
		"success Some new limit we do not know · it resets at noon":       {"12", "usage limit"},
		"success API Error: 429 Too many requests":                        {"12", ""},
		"success API Error: 529 overloaded_error":                         {"12", ""},
		"success API Error: 500 Internal server error":                    {"13", ""},
		"success Your seat type doesn't include extra usage":              {"13", ""},
		"success Your usage allocation has been disabled by your admin":   {"13", ""},
		"success Your group's usage limit is set to $0":                   {"13", ""},
		"success API Error: Server is temporarily limiting requests (not your usage limit) · This request would exceed your account's rate limit.": {"12", ""}, // a short throttle: this card waits, the provider is not held
		"success API Error: Request rejected (429) · This request would exceed your account's rate limit.":                                         {"12", ""},
		"no result event sockfwd died":                                     {"13", ""},
		"success Prompt is too long":                                       {"15:context", ""},
		"success API Error: 401 {\"type\":\"error\"} authentication_error": {"11", ""},
	} {
		if got := harnessSh(t, "", `exit_class "$1"`, text); got != want[0] {
			t.Errorf("exit_class %q = %s, want %s", text, got, want[0])
		}
		if got := harnessSh(t, "", `limit_kind "$1"`, text); got != want[1] {
			t.Errorf("limit_kind %q = %q, want %q", text, got, want[1])
		}
	}
}

func TestTheReportOfALimitNamesTheTimeOfTheLastRejectedEvent(t *testing.T) {
	const rejected = `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1798080000,"rateLimitType":"five_hour"}}` + "\n"
	const allowed = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1798000000,"rateLimitType":"five_hour"}}` + "\n"
	for _, c := range []struct{ name, stream, text, want string }{
		{"event and text", allowed + rejected, "success You've hit your session limit · resets 1:40am (UTC)", `session limit 1798080000`},
		{"text only", allowed, "success You've hit your weekly limit · resets Dec 27, 1am (UTC)", `weekly limit 0`},
		{"event only", rejected, "success Request refused", `session limit 1798080000`},
		{"a stale event and an overload", rejected + allowed, "success API Error: 529 overloaded_error", ``},
	} {
		out := harnessSh(t, c.stream, `run_limit 12 "$1"`, c.text)
		got := ""
		if out != "" {
			var l struct {
				Kind     string `json:"kind"`
				ResetsAt int64  `json:"resets_at"`
				Text     string `json:"text"`
			}
			if err := json.Unmarshal([]byte(out), &l); err != nil || l.Text == "" {
				t.Fatalf("%s: %q %v", c.name, out, err)
			}
			b, _ := json.Marshal(l.ResetsAt)
			got = l.Kind + " " + string(b)
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// With paid extra usage the CLI's event says "rejected" while its requests are served: a fault in such a run is no limit.
func TestAnEventAloneMakesNoLimit(t *testing.T) {
	const overage = `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1798080000,"rateLimitType":"seven_day","isUsingOverage":true}}` + "\n"
	const rejected = `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1798080000,"rateLimitType":"seven_day"}}` + "\n"
	for _, c := range []struct{ stream, text, exit, limit string }{
		{overage, "no result event MCP server crashed", "13", ""},
		{overage, "success API Error: 500 Internal server error", "13", ""},
		{overage, "success API Error: 529 overloaded_error", "12", ""},
		{rejected, "no result event MCP server crashed", "13", ""},
		{rejected, "success API Error: 500 Internal server error", "13", ""},
		{overage, "success You've hit your weekly limit", "12", `"weekly limit" 0`},
		{rejected, "success API Error: 429 Too many requests", "12", `"weekly limit" 1798080000`},
	} {
		got := harnessSh(t, c.stream, `c="$(exit_class "$1")"; echo "$c"; run_limit "$c" "$1" | jq -r '"\"\(.kind)\" \(.resets_at)"'`, c.text)
		exit, limit, _ := strings.Cut(got, "\n")
		if exit != c.exit || limit != c.limit {
			t.Errorf("%q: exit %s limit %q, want %s %q", c.text, exit, limit, c.exit, c.limit)
		}
	}
}
