package environment

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
)

// Line is one line of the summary at the top of the Environment page: what is set (OK) or what is missing, with the field that fixes it.
type Line struct {
	Text string
	Href string // "": nothing to fix
	OK   bool
}

// summary is what the page says first: the image, the tool servers the workflow's steps call, the skills and the credentials, each set or missing. It reads the form only, and the
// image's check through findings (the same words as the plan page, so the two never disagree).
func (s *Service) summary(ctx context.Context, f Form) []Line {
	var out []Line
	image := "#env-image"
	if f.Workflow {
		image = ImageHref(f.Env.Project)
	}
	pinned, _ := contract.PinnedImage(f.Env.Image.Ref, f.Env.Image.Digest) // "" while no image is pinned: the finding says so
	if fs := (&imageFacts{r: s.UoW.Read().Environments(), project: f.Env.Project}).findings(ctx, pinned); len(fs) > 0 {
		out = append(out, Line{Text: "Image: " + sentence(fs[0].Text), Href: image})
	} else {
		out = append(out, Line{Text: "Image: pinned and checked, it has what the agents' programs need.", OK: true})
	}
	if f.Workflow {
		var open []string
		for _, r := range f.Slots {
			if r.Answer == "" && !r.LeftOver {
				open = append(open, r.Slot)
			}
		}
		sort.Strings(open)
		if len(open) > 0 {
			out = append(out, Line{Text: "Tool servers: the workflow's steps call " + strconv.Itoa(len(open)) + " that " + isAre(len(open)) + " not chosen yet (" + strings.Join(open, ", ") + ").", Href: "#env-slots"})
		} else if len(f.Slots) > 0 {
			out = append(out, Line{Text: "Tool servers: every one the workflow's steps call is chosen.", OK: true})
		}
	}
	if f.Workflow { // everything the plan page lists, once more, unless a line above already links to the same field
		fixes, err := s.ProjectFixes(ctx, f.Env.Project)
		if err != nil {
			out = append(out, Line{Text: "What each run would get could not be worked out now, so nothing here can be called ready. Try again."})
		}
		for _, x := range fixes {
			if !hasTarget(out, f.Home, x.Href) {
				out = append(out, Line{Text: x.Text, Href: onForm(f.Home, x.Href)})
			}
		}
	}
	out = append(out, Line{Text: "Skills: " + countOf(len(f.Env.Skills), "skill") + " chosen here" + roleSkills(f) + ".", Href: "#env-skills", OK: true})
	out = append(out, Line{Text: "Credentials: " + countOf(len(f.Env.Files), "secret file") + " given to every run.", Href: "#env-secrets", OK: true})
	return out
}

// onForm is a link as the form writes it: a field of the form itself as its fragment, any other page as it is.
func onForm(home, href string) string {
	if strings.HasPrefix(href, home+"#") {
		return href[len(home):]
	}
	return href
}

// hasTarget is whether a not-ok line already links to the field href names (a line's address is relative to the form's home).
func hasTarget(ls []Line, home, href string) bool {
	for _, l := range ls {
		if !l.OK && l.Href != "" && l.Href == onForm(home, href) {
			return true
		}
	}
	return false
}

func isAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

func countOf(n int, noun string) string {
	if n == 0 {
		return "no " + noun
	}
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

func roleSkills(f Form) string {
	n := 0
	for _, a := range f.Agents {
		n += len(a.Skills)
	}
	if n == 0 {
		return ""
	}
	return " and " + countOf(n, "skill") + " from the agents"
}

// Missing is how many lines of the summary are problems.
func Missing(ls []Line) int {
	n := 0
	for _, l := range ls {
		if !l.OK {
			n++
		}
	}
	return n
}
