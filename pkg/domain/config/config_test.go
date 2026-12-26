package config

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type rows map[string]string

func (r rows) Lookup(_ context.Context, name string) ([]byte, bool, error) {
	if name == "broken" {
		return nil, false, errors.New("connection lost")
	}
	v, ok := r[name]
	return []byte(v), ok, nil
}

func TestGet(t *testing.T) {
	ctx := context.Background()
	src := rows{"on": "true", "url": `"http://h"`, "num": "3", "nul": "null", "word": `"yes"`}
	b := func(name string, def bool) Key[bool] { return Key[bool]{Name: name, Default: def} }
	s := func(name string) Key[string] { return Key[string]{Name: name, Default: "d"} }
	if v, err := Get(ctx, src, b("on", false)); err != nil || !v {
		t.Errorf("a set bool: %v %v", v, err)
	}
	if v, err := Get(ctx, src, b("missing", true)); err != nil || !v {
		t.Errorf("a missing row must be the default: %v %v", v, err)
	}
	if v, err := Get(ctx, src, s("url")); err != nil || v != "http://h" {
		t.Errorf("a set string: %q %v", v, err)
	}
	for name, k := range map[string]func() error{
		"string as bool":   func() error { _, err := Get(ctx, src, b("word", true)); return err },
		"number as string": func() error { _, err := Get(ctx, src, s("num")); return err },
		"null as bool":     func() error { _, err := Get(ctx, src, b("nul", true)); return err },
		"null as string":   func() error { _, err := Get(ctx, src, s("nul")); return err },
		"a failed read":    func() error { _, err := Get(ctx, src, s("broken")); return err },
	} {
		if err := k(); err == nil || !strings.Contains(err.Error(), "setting ") {
			t.Errorf("%s: want an error naming the setting, got %v", name, err)
		}
	}
}

func TestM3Keys(t *testing.T) {
	for _, n := range []string{AllowUnattendedOAuth.Name, SkillsRepo.Name, ForgejoURL.Name} {
		if n == "" {
			t.Fatal("a key without a name")
		}
	}
	if AllowUnattendedOAuth.Default {
		t.Error("a missing allow_unattended_oauth must not start checks on their own (pkg/deputy refuses a missing row)")
	}
}

func TestMustRefusesAMissingRow(t *testing.T) {
	ctx := context.Background()
	src := rows{"n": "7", "bad": `"x"`}
	k := func(n string) Key[int] { return Key[int]{Name: n, Default: 5} }
	if v, err := Must(ctx, src, k("n")); err != nil || v != 7 {
		t.Errorf("a set row: %v %v", v, err)
	}
	if v, err := Must(ctx, src, k("gone")); err == nil || v != 0 {
		t.Errorf("a missing row is an error, never the default: %v %v", v, err)
	}
	if _, err := Must(ctx, src, k("bad")); err == nil {
		t.Error("a wrong type must be an error")
	}
	if _, err := Must(ctx, src, k("broken")); err == nil {
		t.Error("a read error must surface")
	}
}

// The holds after research (slice 10C): every class of the deputy-owner's actions except backlog triage is held in a research-marked turn, and so is a call to a tool server that
// carries a credential; each held one has its own switch, deputy_after_research_<name>, off by default. Triage is free and has none.
func TestAfterResearchSwitches(t *testing.T) {
	var names []string
	for _, s := range AfterResearchSwitches {
		names = append(names, s.Name)
		if s.Key.Name != "deputy_after_research_"+s.Name || s.Key.Default || s.Title == "" || s.Words == "" {
			t.Errorf("%s: key %q default %v title %q", s.Name, s.Key.Name, s.Key.Default, s.Title)
		}
		if k, ok := AfterResearchKey(s.Name); !ok || k != s.Key {
			t.Errorf("%s: AfterResearchKey %v %v", s.Name, k, ok)
		}
	}
	want := "workflows agents environments projects limits resume never_alone integrations setup updates schedules toolservers"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("held: %s\nwant: %s", got, want)
	}
	if _, ok := AfterResearchKey("cards"); ok || !FreeAfterResearch("cards") || FreeAfterResearch("setup") || FreeAfterResearch("no-such") {
		t.Error("cards (backlog triage) is free after research; every other class is held")
	}
}

// A run_check command at its time limit still ends inside one tool call, with the shortest waits the Limits page allows.
func TestToolCallLimitHoldsARunCheck(t *testing.T) {
	got, err := ToolCallLimit(context.Background(), rows{ResearchWaitMin.Name: "1", SSHTimeoutSeconds.Name: "1"})
	if err != nil || got < RunCheckLimit+ToolCallMargin {
		t.Errorf("tool-call limit %s (%v), want at least %s", got, err, RunCheckLimit+ToolCallMargin)
	}
}
