package main

import (
	"errors"
	"testing"
)

// The Skill sources page shows what ops/skills/skills.sh said, not the command around it.
func TestScriptWords(t *testing.T) {
	for in, want := range map[string]string{
		"skills mirror: exit status 1: mirror: fatal: Authentication failed for 'http://127.0.0.1:3030/x.git/'\nmirror: http://127.0.0.1:3030/x.git could not be cloned": "Authentication failed for 'http://127.0.0.1:3030/x.git/'; http://127.0.0.1:3030/x.git could not be cloned",
		"skills export: exit status 1: export: the repository does not hold the commit abc":                                                                              "the repository does not hold the commit abc",
		"skills mirror: signal: killed: ": "skills mirror: signal: killed:",
	} {
		if got := scriptWords(errors.New(in)); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
