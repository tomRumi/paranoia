package environment

import (
	"slices"
	"strings"
	"testing"
)

// The egress list as typed: one "host mode" per line, read back as it was typed; a line the proxy would misread, an address, a whole top-level domain, a never-list host (or
// one covering it) and a host twice are refused in words.
func TestParseEgressReadsTheTypedListAndRefusesInWords(t *testing.T) {
	never := []string{"www.real-site.example"}
	rows, err := ParseEgress("files.example.org rw\r\n\n.mirror.example.org both\napi.example.org ro", never)
	want := []EgressRow{{"files.example.org", "rw"}, {".mirror.example.org", "both"}, {"api.example.org", "ro"}}
	if err != nil || !slices.Equal(rows, want) || EgressText(rows) != "files.example.org rw\n.mirror.example.org both\napi.example.org ro" {
		t.Fatalf("%v %+v", err, rows)
	}
	for line, words := range map[string]string{"files.example.org": "Every line needs its mode", "a b rw": "Every line needs its mode", "a/b rw": "not a host name", "x.org:443 rw": "not a host name", "10.0.0.1 rw": "IP address",
		".org rw": "top-level domain", ".real-site.example rw": "on no list, ever", "WWW.Real-Site.Example. ro": "on no list, ever", "a.org rw\na.org ro": "listed twice"} {
		if _, err := ParseEgress(line, never); err == nil || !strings.Contains(err.Error(), words) {
			t.Errorf("%q: %v, want %q", line, err, words)
		}
	}
	if EgressText([]EgressRow{{Host: "old.example.org"}}) != "old.example.org both" {
		t.Fatal("a row with no mode reads as both")
	}
}

// The limits a version may hold, in words.
func TestLimitsCheck(t *testing.T) {
	if err := (Limits{Memory: "2g", CPUs: 2, Pids: 256, StateMB: 512}).Check(); err != nil {
		t.Fatal(err)
	}
	for _, l := range []Limits{{Memory: "2", CPUs: 2, Pids: 256, StateMB: 512}, {Memory: "2g", CPUs: 0, Pids: 256, StateMB: 512}, {Memory: "2g", CPUs: 2, Pids: 1, StateMB: 512}, {Memory: "2g", CPUs: 2, Pids: 256, StateMB: 1}} {
		if l.Check() == nil {
			t.Errorf("%+v passed", l)
		}
	}
}

// Asked slots are the nodes' cfg.mcp less the fixed tools, each with the nodes that ask, sorted.
func TestAskedSlots(t *testing.T) {
	got := AskedSlots([]WorkflowNode{{ID: "n8", Slots: []string{"target", "playwright"}}, {ID: "n3", Slots: []string{"target", "project_memory"}}})
	if len(got) != 2 || !slices.Equal(got["target"], []string{"n3", "n8"}) || !slices.Equal(got["playwright"], []string{"n8"}) {
		t.Fatalf("%v", got)
	}
}
