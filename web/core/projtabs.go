package core

import "strings"

// Tab is one entry of a page's sub-nav.
type Tab struct {
	Label, Href, ID string
	On              bool
}

// projectTabs is the project page's sub-nav, one list for every screen under /projects/{slug}: the shell draws it from the path, so the screens that live there (projects,
// setup, workflows, targets, container, websites, secrets, memory) carry no buttons of their own to each other. The Container tab holds the Image page too. A Sub that starts with @ is a page outside the
// project's own paths, followed by the slug: the Board tab is the project's board.
var projectTabs = []struct{ Label, Sub, ID string }{
	{"Overview", "", "tab-overview"},
	{"Board", "@/board/", "tab-board"},
	{"Workflow", "/workflow", "tab-workflow"},
	{"Targets", "/targets", "tab-targets"},
	{"Container", "/container", "tab-container"},
	{"Websites", "/websites", "tab-websites"},
	{"Secrets", "/secrets", "tab-secrets"},
	{"Instructions", "/instructions", "tab-instructions"},
	{"Memory", "/memory", "tab-memory"},
	{"Settings", "/settings", "tab-settings"},
}

// ProjectTabs gives the sub-nav for a path under /projects/{slug}, with the tab of that path on; nil for any other path (the list, New project). system is whether the
// project is Paranoia's own (projects.kind system): it takes no cards, so it has no board and no Board tab.
func ProjectTabs(path string, system bool) []Tab {
	rest, ok := strings.CutPrefix(path, "/projects/")
	if !ok {
		return nil
	}
	slug, sub, _ := strings.Cut(rest, "/")
	if slug == "" || slug == "new" {
		return nil
	}
	if sub != "" {
		sub = "/" + strings.SplitN(sub, "/", 2)[0]
	}
	if sub == "/environment" { // the Image page, the plan page and the old address are the Container tab's
		sub = "/container"
	}
	out := make([]Tab, 0, len(projectTabs))
	for _, t := range projectTabs {
		if system && t.ID == "tab-board" {
			continue
		}
		if abs, ok := strings.CutPrefix(t.Sub, "@"); ok {
			out = append(out, Tab{Label: t.Label, Href: abs + slug, ID: t.ID})
			continue
		}
		out = append(out, Tab{Label: t.Label, Href: "/projects/" + slug + t.Sub, ID: t.ID, On: t.Sub == sub})
	}
	return out
}
