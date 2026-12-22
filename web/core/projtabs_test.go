package core

import "testing"

// Every screen under /projects/{slug} gets the same sub-nav with the tab of its path on; the list and New project get none.
func TestProjectTabsFollowThePath(t *testing.T) {
	on := func(path string) string {
		for _, x := range ProjectTabs(path, false) {
			if x.On {
				return x.Label
			}
		}
		return ""
	}
	for path, want := range map[string]string{
		"/projects/demo": "Overview", "/projects/demo/settings": "Settings", "/projects/demo/workflow": "Workflow", "/projects/demo/workflow/update": "Workflow",
		"/projects/demo/environment": "Container", "/projects/demo/environment/image": "Container", "/projects/demo/environment/image/builds/7": "Container", "/projects/demo/memory": "Memory",
		"/projects/demo/container": "Container", "/projects/demo/websites": "Websites", "/projects/demo/secrets": "Secrets", "/projects/demo/targets": "Targets",
		"/projects/demo/instructions": "Instructions",
	} {
		if got := on(path); got != want {
			t.Errorf("%s: tab on %q, want %q", path, got, want)
		}
	}
	for _, path := range []string{"/projects", "/projects/", "/projects/new", "/board/demo", "/integrations/defaults"} {
		if tabs := ProjectTabs(path, false); tabs != nil {
			t.Errorf("%s has project tabs %v", path, tabs)
		}
	}
	got := map[string]string{}
	for _, x := range ProjectTabs("/projects/demo/settings", false) {
		got[x.Label] = x.Href
	}
	for label, href := range map[string]string{"Workflow": "/projects/demo/workflow", "Container": "/projects/demo/container", "Websites": "/projects/demo/websites", "Secrets": "/projects/demo/secrets", "Targets": "/projects/demo/targets", "Board": "/board/demo", "Settings": "/projects/demo/settings"} {
		if got[label] != href {
			t.Errorf("tab %s links %q, want %q", label, got[label], href)
		}
	}
}

// Paranoia's own project takes no cards and has no board: its tabs never link to one (the overflow walk followed /board/ao to a 404, 29 Nov).
func TestTheSystemProjectHasNoBoardTab(t *testing.T) {
	for _, x := range ProjectTabs("/projects/ao/memory", true) {
		if x.ID == "tab-board" {
			t.Fatalf("the system project's tabs link to a board: %+v", x)
		}
	}
	var board bool
	for _, x := range ProjectTabs("/projects/demo/memory", false) {
		board = board || x.ID == "tab-board"
	}
	if !board {
		t.Fatal("a work project's tabs have no Board tab")
	}
}
