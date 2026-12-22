package environment

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// Compare names each difference between what was planned and what the run received, both ways, tools first, each list by name; a run that received its plan has none.
func TestCompareNamesEveryDifferenceBothWays(t *testing.T) {
	p := Compose(Inputs{Mode: "rw", Servers: fixtureServers, Env: Environment{Extra: []int64{1, 2}, Carried: []string{"browser"}, Files: []FileUse{{Secret: 1, File: "admin-password"}}}})
	notCarried := Compose(Inputs{Mode: "rw", Servers: fixtureServers, Env: Environment{Extra: []int64{1, 2}}})
	all := []string{"site", "browser", "project_memory", "agent_memory"}
	for _, c := range []struct {
		name string
		plan RunPlan
		got  Received
		want []Mismatch
	}{
		{"everything received", p, Received{Source: "fake", Tools: all, SecretFiles: []string{"admin-password"}}, nil},
		{"the same, reported in another order and twice", p, Received{Source: "fake", Tools: append([]string{"agent_memory", "browser"}, all...), SecretFiles: []string{"admin-password"}}, nil},
		{"a planned tool missing, an extra one", p, Received{Source: "fake", Tools: []string{"agent_memory", "browser", "project_memory", "extra"}, SecretFiles: []string{"admin-password"}},
			[]Mismatch{{What: "tool", Name: "site", Planned: true}, {What: "tool", Name: "extra"}}},
		{"a planned file missing, an extra one", p, Received{Source: "fake", Tools: all, SecretFiles: []string{"other"}},
			[]Mismatch{{What: "secret file", Name: "admin-password", Planned: true}, {What: "secret file", Name: "other"}}},
		{"nothing received", p, Received{Source: "fake"},
			[]Mismatch{{What: "tool", Name: "agent_memory", Planned: true}, {What: "tool", Name: "browser", Planned: true}, {What: "tool", Name: "project_memory", Planned: true},
				{What: "tool", Name: "site", Planned: true}, {What: "secret file", Name: "admin-password", Planned: true}}},
		{"a stdio server the image does not carry is not planned as given", notCarried, Received{Source: "fake", Tools: all},
			[]Mismatch{{What: "tool", Name: "browser"}}},
	} {
		if got := Compare(c.plan, c.got); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, got, c.want)
		}
	}
}

// Skills: the plan's names are qualified, the run reports folder names; the harness's always-present set and the repository's own skills are taken out first, so "no third" holds.
// What the launcher gave (image, network, mounted skills) is compared whenever it was recorded; the harness half only once the harness reported it. The factory server is never a mismatch.
func TestCompareSkillsImageAndNetwork(t *testing.T) {
	p := RunPlan{Image: "img@sha256:aa", Skills: []SkillUse{{Name: "team/audit"}, {Name: "greet"}}, Egress: []EgressUse{{Host: "api.example.com"}}}
	l := Launched{Image: "img@sha256:aa", Skills: []string{"audit", "greet"}, Egress: []string{"api.example.com"}}
	always := []string{"loop", "debug"}
	hid := l
	hid.Hidden = []string{"audit"}
	for _, c := range []struct {
		name string
		got  Received
		want []Mismatch
	}{
		{"all given, built-ins, the repository's own and the factory reported too", Received{Source: "claude", Skills: []string{"debug", "greet", "audit", "loop", "repo-own"}, RepoSkills: []string{"repo-own"}, Tools: []string{"factory"}, Launcher: l, Always: always}, nil},
		{"a third skill the harness listed", Received{Source: "claude", Skills: []string{"greet", "audit", "loop", "stray"}, Launcher: l, Always: always}, []Mismatch{{What: "skill", Name: "stray"}}},
		{"a skill not loaded", Received{Source: "pi", Skills: []string{"greet"}, Launcher: l}, []Mismatch{{What: "skill", Name: "audit", Planned: true}}},
		{"no harness half yet: only the launcher's", Received{Launcher: Launched{Image: "img@sha256:bb", Egress: []string{"api.example.com", "other.example.com"}}},
			[]Mismatch{{What: "image", Name: "img@sha256:aa", Planned: true}, {What: "image", Name: "img@sha256:bb"}, {What: "network host", Name: "other.example.com"},
				{What: "mounted skill", Name: "audit", Planned: true}, {What: "mounted skill", Name: "greet", Planned: true}}},
		{"the launcher mounted a skill the plan does not hold", Received{Launcher: Launched{Image: "img@sha256:aa", Skills: []string{"audit", "greet", "extra"}, Egress: []string{"api.example.com"}}},
			[]Mismatch{{What: "mounted skill", Name: "extra"}}},
		{"a hidden skill (user-invocable: false) the harness did not list", Received{Source: "claude", Skills: []string{"greet", "loop"}, Launcher: hid, Always: always}, nil},
		{"a hidden skill the harness listed all the same", Received{Source: "claude", Skills: []string{"greet", "audit"}, Launcher: hid}, nil},
		{"hidden names only what the launcher read: another missing skill still counts", Received{Source: "claude", Skills: []string{"audit"}, Launcher: hid},
			[]Mismatch{{What: "skill", Name: "greet", Planned: true}}},
		{"nothing recorded", Received{}, nil},
	} {
		if got := Compare(p, c.got); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.name, got, c.want)
		}
	}
}

// runs.received holds the two halves; the harness half is missing until the run ends, and NULL is a run from before.
func TestReadReceived(t *testing.T) {
	r, ok, err := ReadReceived([]byte(`{"launcher":{"image":"i","skills":["a"],"hidden":["a"],"egress":["h"]},"harness":{"source":"fake: as seen in the container","skills":["a"],"tools":["t"],"secret_files":["f"],"env_names":["PROVIDER_API_KEY"]}}`), []string{"x"})
	if err != nil || !ok || !r.Reported() || r.Launcher.Image != "i" || !reflect.DeepEqual(r.Skills, []string{"a"}) || !reflect.DeepEqual(r.Always, []string{"x"}) || r.EnvNames[0] != "PROVIDER_API_KEY" || !reflect.DeepEqual(r.Launcher.Hidden, []string{"a"}) {
		t.Fatalf("read %+v ok=%v err=%v", r, ok, err)
	}
	if r, ok, err := ReadReceived([]byte(`{"launcher":{"image":"i"}}`), nil); err != nil || !ok || r.Reported() {
		t.Fatalf("launcher half only: %+v ok=%v err=%v", r, ok, err)
	}
	if _, ok, err := ReadReceived(nil, nil); ok || err != nil {
		t.Fatalf("NULL: ok=%v err=%v", ok, err)
	}
	if _, _, err := ReadReceived([]byte(`{"harness":[1]}`), nil); err == nil {
		t.Fatal("a harness half that is not an object was read")
	}
	if MountName("team/audit") != "audit" || MountName("greet") != "greet" {
		t.Fatal("MountName")
	}
}

// OwnTools leaves out the product's own servers (FixedTools), which no environment gives; Unlisted names only the hidden skills the harness did not list.
func TestOwnToolsAndUnlisted(t *testing.T) {
	r := Received{Skills: []string{"greet"}, Tools: []string{"factory", "site", "project_memory", "agent_memory", "browser"}, Launcher: Launched{Hidden: []string{"quiet", "greet"}}}
	if got := r.OwnTools(); !reflect.DeepEqual(got, []string{"browser", "site"}) {
		t.Errorf("own tools: %v", got)
	}
	if got := r.Unlisted(); !reflect.DeepEqual(got, []string{"quiet"}) {
		t.Errorf("unlisted: %v", got)
	}
}

// received.json is the agent's file, so a harness half that is unreadable or names no source must never pass for "not reported": it is read back as Invalid, with its reason, and
// the comparison lists it as a difference. (The store writes the stored half the way this test does: {"unreadable": reason}.)
func TestAnUnusableHarnessHalfIsADifferenceNeverNotReported(t *testing.T) {
	p := RunPlan{Image: "img"}
	for _, raw := range []string{`[1,2]`, `{"skills":"a"}`, `{"skills":["evil"],"tools":["x"]}`, `{"source":"\u0001","skills":["evil"]}`, `{"source":"\u202e\u200b","skills":["evil"]}`, `"x"`} {
		_, why := CleanReceived([]byte(raw))
		if why == "" {
			t.Errorf("%s: kept", raw)
			continue
		}
		stored, _ := json.Marshal(map[string]any{"launcher": Launched{Image: "img"}, "harness": map[string]string{"unreadable": why}})
		r, ok, err := ReadReceived(stored, nil)
		if err != nil || !ok || r.Reported() || r.Invalid != why {
			t.Errorf("%s: read %+v ok=%v err=%v", raw, r, ok, err)
		}
		if got := Compare(p, r); !reflect.DeepEqual(got, []Mismatch{{What: HarnessReport, Name: why}}) {
			t.Errorf("%s: compare %v", raw, got)
		}
	}
	// a stored half that names no source (a row written before) is invalid too; a missing half is not
	r, _, _ := ReadReceived([]byte(`{"launcher":{"image":"img"},"harness":{"skills":["a"]}}`), nil)
	if r.Reported() || r.Invalid == "" {
		t.Errorf("a stored half with no source: %+v", r)
	}
	if r, _, _ := ReadReceived([]byte(`{"launcher":{"image":"img"}}`), nil); r.Invalid != "" || r.Reported() {
		t.Errorf("no half: %+v", r)
	}
}

// Names lose control characters and Unicode format characters (a bidi override reorders what a page shows), and keep their caps.
func TestCleanNameDropsFormatCharacters(t *testing.T) {
	r, why := CleanReceived([]byte(`{"source":"a\u202eb\u200bc\ufeff","skills":["x\u2066y\u0007"]}`))
	if why != "" || r.Source != "abc" || !reflect.DeepEqual(r.Skills, []string{"xy"}) {
		t.Fatalf("%+v %q", r, why)
	}
	if got := cleanName(strings.Repeat("é", 500)); len(got) > maxReceivedName {
		t.Fatalf("cap: %d", len(got))
	}
}
