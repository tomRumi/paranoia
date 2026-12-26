package main

import (
	"context"
	"os"
	"strings"
	"testing"

	domain "agent_orchestrator/pkg/domain/integrations"
)

// PAR-207: only something of a token's form is ever written, and the exit code says whose token lacks a right.
func TestOnlyATokenIsReadFromStdin(t *testing.T) {
	for in, want := range map[string]bool{
		"0123456789abcdef0123456789abcdef01234567":   true,
		"0123456789abcdef0123456789abcdef01234567\n": true,
		"github_pat_11ABCDEFG0123456789_abcdefghij":  true,
		"":                                   false,
		"Error":                              false,
		"Command error: user does not exist": false,
		"warning: slow database0123456789abcdef0123456789abcdef01234567": false,
		"0123456789abcdef0123456789abcdef01234567\nfailed":               false,
		strings.Repeat("a", 2000):                                        false,
	} {
		if _, ok := readToken(strings.NewReader(in)); ok != want {
			t.Errorf("%q: %v, want %v", in, ok, want)
		}
	}
}

// The refusal comes before the database or the broker is opened, so nothing can have been written.
func TestCodehostTokenRefusesAMessageBeforeOpeningAnything(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.WriteString("Command error: cannot make a token")
	w.Close()
	old := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = old }()
	t.Setenv("AO_DSN", "host=/nonexistent")
	if code := codehostCmd(context.Background(), []string{"token", "forgejo"}); code != 1 {
		t.Fatalf("exit %d", code)
	}
}

func TestCheckExitSaysWhoseTokenLacksARight(t *testing.T) {
	lacks := []string{"read:issue"}
	for _, c := range []struct {
		h    domain.CodeHost
		c    domain.Check
		word string
		code int
	}{
		{domain.CodeHost{Bundled: true, Bot: "paranoia-bot"}, domain.Check{OK: true, Lacks: []string{}}, "ok", 0},
		{domain.CodeHost{Bundled: true, Bot: "paranoia-bot"}, domain.Check{OK: true, Lacks: lacks}, "lacks", codeRenewable},
		{domain.CodeHost{Bundled: true, Bot: "somebody"}, domain.Check{OK: true, Lacks: lacks}, "lacks", codeLacks},
		{domain.CodeHost{Bot: "paranoia-bot"}, domain.Check{OK: true, Lacks: lacks}, "lacks", codeLacks},
		{domain.CodeHost{Bundled: true, Bot: "paranoia-bot"}, domain.Check{}, "unknown", codeUnknown},
	} {
		if word, code := checkWord(c.h, c.c); word != c.word || code != c.code {
			t.Errorf("%+v %+v: %s %d, want %s %d", c.h, c.c, word, code, c.word, c.code)
		}
	}
}
