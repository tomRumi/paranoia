package redact_test

import (
	"testing"

	"agent_orchestrator/pkg/redact"
)

func TestShownMasksTheStartOfAValueAtACut(t *testing.T) {
	const login, pair = "Zk7pQv-deploy", "Zk7pQv-deploy:Kw8nR2xTq5"
	const lines = "Hd5mWq9rLt2x\nab12\nR7tYuH3vBnJ5" // a line under MinLen has no form of its own
	s := redact.New(login, pair, lines)
	m := redact.Mask
	for in, want := range map[string]string{
		"a Zk7pQv-deploy:Kw8n":                   "a " + m,
		"a Zk7pQv-deploy:Kw8n...":                "a " + m + "...",
		"a Zk7pQv-deploy:Kw8n…":                  "a " + m + "…",
		"a Zk7pQv-deploy:Kw8n -- result failed":  "a " + m + " -- result failed",
		"a Zk7pQv-deploy:Kw8n\x00next line":      "a " + m + "\x00next line",
		"b Hd5mWq9rLt2x\nab12\nR7tY":             "b " + m,
		"six Zk7pQv":                             "six " + m,
		"five Zk7pQ":                             "five Zk7pQ",               // under MinPiece
		"Zk7pQv-dep and more text":               "Zk7pQv-dep and more text", // no cut there
		"a whole Zk7pQv-deploy:Kw8nR2xTq5 value": "a whole " + m + " value",
	} {
		b := []byte(in)
		if got := string(s.Shown(b)); got != want || string(b) != in {
			t.Errorf("%q: got %q, want %q (input now %q)", in, got, want, b)
		}
	}
	if got := string((*redact.Set)(nil).Shown([]byte("Zk7pQv"))); got != "Zk7pQv" {
		t.Errorf("no set: %q", got)
	}
}
