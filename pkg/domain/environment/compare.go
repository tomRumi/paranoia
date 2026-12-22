package environment

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Received is what a run reported it was given (design v3 M4 §6.3): the harness's /outbox/received.json, names only, and what the launcher knows itself. runs.received
// holds both halves as {"harness": {...}, "launcher": {...}}.
type Received struct {
	Source      string   `json:"source"`       // who reported the harness half, in words ("fake: as seen in the container", "claude: its own init event", "pi: as passed")
	Skills      []string `json:"skills"`       // the skills the harness listed or passed (each the name of its folder under /skills)
	RepoSkills  []string `json:"repo_skills"`  // the repository's own skills the harness also loaded (claude: /work/.claude/skills): named by the plan's note, never a mismatch
	Tools       []string `json:"tools"`        // the tool servers the harness started or reached
	SecretFiles []string `json:"secret_files"` // the file names under /run/secrets
	EnvNames    []string `json:"env_names"`    // the names of the known credential variables that were set (never a value)
	Launcher    Launched `json:"-"`
	// Always is what the harness lists with nothing delivered: measured by its release proof from a run with no skills (seed.Proof.Always), never a hand-kept list.
	// Compare takes it out of Skills.
	Always []string `json:"-"`
	// Invalid is why the harness half cannot be used, when the harness reported one that is unreadable or names no source: "" for a half that was read, and for none at all.
	Invalid string `json:"-"`
}

// Launched is what the launcher itself gave the run: the pinned image, a mount per skill, the egress list it wrote for the proxy. Hidden are the mounted skills whose SKILL.md
// says `user-invocable: false`, read host-side from the skills export (trusted, not the run's word): claude leaves those out of the skills its init event lists.
type Launched struct {
	Image  string   `json:"image"`
	Skills []string `json:"skills"`
	Hidden []string `json:"hidden,omitempty"`
	Egress []string `json:"egress"`
}

// MaxReceived is the largest received.json the host reads: names only, so far smaller than this.
const MaxReceived = 64 << 10

// Caps of what is kept of the harness half: it is a file the agent writes, so it is cleaned, never stored as it came.
const (
	maxReceivedItems = 200 // names per list
	maxReceivedName  = 200 // bytes per name, and for Source
)

// CleanReceived is the harness half as it is stored: raw (the agent's received.json) read into Received, so unknown fields are dropped, and every name cut at a control character
// (NUL included: Postgres jsonb refuses it) or a Unicode format character (a bidi override), at maxReceivedName bytes and at maxReceivedItems per list. reason is "" when the half was kept, else why nothing is: a value that is
// not an object, or not JSON, or one that names no source (nothing says who reported it), gives the empty Received and the reason.
func CleanReceived(raw []byte) (r Received, reason string) {
	if err := json.Unmarshal(raw, &r); err != nil {
		return Received{}, "it is not the names object it should be"
	}
	if r.Source = cleanName(r.Source); r.Source == "" {
		return Received{}, "it names no source"
	}
	for _, l := range []*[]string{&r.Skills, &r.RepoSkills, &r.Tools, &r.SecretFiles, &r.EnvNames} {
		out := []string{}
		for _, n := range *l {
			if n = cleanName(n); n != "" && len(out) < maxReceivedItems {
				out = append(out, n)
			}
		}
		*l = out
	}
	return r, ""
}

// cleanName drops control and format characters (Cc, Cf) and invalid UTF-8, then cuts at maxReceivedName bytes on a character edge.
func cleanName(s string) string {
	s = strings.Map(func(c rune) rune {
		if c == utf8.RuneError || unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			return -1
		}
		return c
	}, s)
	for len(s) > maxReceivedName {
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	return s
}

// ReadReceived reads runs.received and the harness's always-present set. ok is false while nothing was recorded (a run from before, or one that has not started). Three states
// of the harness half: none (Source empty, Invalid empty: the run has not ended, or its harness wrote none), read (Source set), and reported but unusable (Invalid says why: the
// store wrote {"unreadable": reason}, or a half that names no source).
func ReadReceived(raw []byte, always []string) (r Received, ok bool, err error) {
	if len(raw) == 0 || string(raw) == "null" {
		return Received{}, false, nil
	}
	var halves struct {
		Harness *struct {
			Received
			Unreadable string `json:"unreadable"`
		} `json:"harness"`
		Launcher Launched `json:"launcher"`
	}
	if err := json.Unmarshal(raw, &halves); err != nil {
		return Received{}, false, fmt.Errorf("what the run received cannot be read: %w", err)
	}
	if h := halves.Harness; h != nil {
		switch r = h.Received; {
		case h.Unreadable != "":
			r = Received{Invalid: h.Unreadable}
		case r.Source == "":
			r.Invalid = "it names no source"
		}
	}
	r.Launcher, r.Always = halves.Launcher, always
	return r, true, nil
}

// Reported says whether the harness half is there and usable (the run ended and its harness wrote a received.json that was read).
func (r Received) Reported() bool { return r.Source != "" && r.Invalid == "" }

// Delivered are the skills the harness reported that were delivered: its list without the always-present set and the repository's own.
func (r Received) Delivered() []string {
	var out []string
	for _, s := range r.Skills {
		if !slices.Contains(r.Always, s) && !slices.Contains(r.RepoSkills, s) {
			out = append(out, s)
		}
	}
	return sorted(out)
}

// OwnTools are the tool servers the harness reported without the product's own (FixedTools): the ones an environment gives.
func (r Received) OwnTools() []string {
	var out []string
	for _, t := range r.Tools {
		if !Fixed(t) {
			out = append(out, t)
		}
	}
	return sorted(out)
}

// Unlisted are the hidden skills (Launched.Hidden) the harness did not list: given, and not a difference, since a harness may leave a skill that is not user-invocable out of
// what it reports.
func (r Received) Unlisted() []string {
	var out []string
	for _, s := range r.Launcher.Hidden {
		if !slices.Contains(r.Skills, s) {
			out = append(out, s)
		}
	}
	return sorted(out)
}

// MountName is the folder a skill of a plan is given at, /skills/<MountName>: the skill's own name, without its source.
func MountName(qualified string) string { return qualified[strings.LastIndex(qualified, "/")+1:] }

// HarnessReport is the Mismatch.What of a harness half that is unreadable or invalid; its Name is the reason, in words.
const HarnessReport = "harness report"

// Mismatch is one difference between a plan and what the run received.
type Mismatch struct {
	What    string // "image", "network host", "mounted skill", "skill", "tool" or "secret file"
	Name    string
	Planned bool // true: planned and not received; false: received and not planned
}

// Given are the names of the tool servers a run of p is given: every http server, and every stdio server the image carries.
func (p RunPlan) Given() []string {
	var out []string
	for _, t := range p.Tools {
		if t.Kind == KindHTTP || t.Carried {
			out = append(out, t.Name)
		}
	}
	return out
}

// SkillMounts are the folder names of the plan's skills under /skills.
func (p RunPlan) SkillMounts() []string {
	var out []string
	for _, s := range p.Skills {
		out = append(out, MountName(s.Name))
	}
	return out
}

// Compare lists the differences between the plan and what the run received: what the launcher gave (image, network, mounted skills), then what the harness reported (skills, tools,
// secret files), each list sorted by name. The factory server is the product's own and never planned: a harness that names it is no mismatch; nor is a hidden skill (Unlisted)
// the harness did not list.
func Compare(p RunPlan, r Received) []Mismatch {
	var out []Mismatch
	if r.Launcher.Image != "" {
		var hosts []string
		for _, e := range p.Egress {
			hosts = append(hosts, e.Host)
		}
		out = append(append(out, diff("image", []string{p.Image}, []string{r.Launcher.Image})...), diff("network host", hosts, r.Launcher.Egress)...)
		out = append(out, diff("mounted skill", p.SkillMounts(), r.Launcher.Skills)...)
	}
	if r.Invalid != "" { // the harness reported, and what it wrote cannot be compared: that is a difference, never "not reported"
		return append(out, Mismatch{What: HarnessReport, Name: r.Invalid})
	}
	if !r.Reported() {
		return out
	}
	var files, tools []string
	for _, f := range p.Files {
		files = append(files, f.File)
	}
	given := p.Given()
	for _, t := range r.Tools {
		if slices.Contains(given, t) || !Fixed(t) {
			tools = append(tools, t)
		}
	}
	var want []string // the plan's skills, without the hidden ones the harness did not list (Unlisted)
	for _, s := range p.SkillMounts() {
		if !slices.Contains(r.Unlisted(), s) {
			want = append(want, s)
		}
	}
	out = append(out, diff("skill", want, r.Delivered())...)
	return append(append(out, diff("tool", given, tools)...), diff("secret file", files, r.SecretFiles)...)
}

func diff(what string, planned, got []string) []Mismatch {
	var out []Mismatch
	for _, n := range sorted(planned) {
		if !slices.Contains(got, n) {
			out = append(out, Mismatch{What: what, Name: n, Planned: true})
		}
	}
	for _, n := range sorted(got) {
		if !slices.Contains(planned, n) {
			out = append(out, Mismatch{What: what, Name: n})
		}
	}
	return out
}

func sorted(s []string) []string {
	s = slices.Clone(s)
	slices.Sort(s)
	return slices.Compact(s)
}
