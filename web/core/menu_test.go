package core

import (
	"strings"
	"testing"
)

// The sidebar is the design's menu: its groups, labels and order are pinned here, with every item live.
// "-" is a group without a label (a divider); Setup sits in the footer beside Settings.
func TestMenuGroupsLabelsAndOrder(t *testing.T) {
	s := New(nil, 1)
	for _, n := range navOrder {
		s.Live(n.Key, "/"+n.Key)
	}
	var got []string
	for _, n := range s.nav(0, 0) {
		got = append(got, n.Group+"|"+n.Label)
	}
	want := []string{
		"Work|Inbox", "|Board", "|Decisions", "|Chat",
		"-|Projects", "|Workflows", "|Agents",
		"Resources|Models", "|Tool servers", "|Memory", "|Code hosts", "|Credentials", "|Skills", "|Defaults for new projects",
		"Operate|Runs", "|Health", "|Activity",
		"|Setup", "|Settings", // the footer items: no group
	}
	if g, w := strings.Join(got, "\n"), strings.Join(want, "\n"); g != w {
		t.Fatalf("menu:\n%s\nwant:\n%s", g, w)
	}
	if nav := s.nav(0, 0); !nav[len(nav)-1].Foot || nav[len(nav)-1].Key != "settings" {
		t.Errorf("Settings is not the last footer item: %+v", nav[len(nav)-1])
	}
	for _, k := range []string{"schedules"} {
		for _, n := range navOrder {
			if n.Key == k {
				t.Errorf("%s is in the menu but has no screen", k)
			}
		}
	}
}
