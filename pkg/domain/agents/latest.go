package agents

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// "Latest <family>": an agent may hold a family of Claude models in place of one model id. Family and version are read from the id itself
// (claude-<family>-<major>[-<minor>][-<date>]), never from a list: a model typed on the Models page counts at once. An id of any other form is never "latest".

var claudeID = regexp.MustCompile(`^claude-([a-z]+)-(\d{1,3})(?:-(\d{1,3}))?(?:-(\d{8}))?$`)

const latestPrefix = "latest:"

var latestChoice = regexp.MustCompile(`^` + latestPrefix + `([a-z]+)$`)

type modelID struct {
	family             string
	major, minor, date int
}

func parseModelID(id string) (modelID, bool) {
	m := claudeID.FindStringSubmatch(id)
	if m == nil {
		return modelID{}, false
	}
	n := func(s string) int { v, _ := strconv.Atoi(s); return v }
	return modelID{family: m[1], major: n(m[2]), minor: n(m[3]), date: n(m[4])}, true
}

// newer orders two ids of one family: by version as numbers; of one version the undated id wins, else the later date.
func newer(a, b modelID) int {
	dated := func(x modelID) int {
		if x.date == 0 {
			return 1 << 30
		}
		return x.date
	}
	return cmp.Or(cmp.Compare(a.major, b.major), cmp.Compare(a.minor, b.minor), cmp.Compare(dated(a), dated(b)))
}

// LatestModel is the newest model of the family among offered; "" when there is none.
func LatestModel(family string, offered []string) string {
	best, at := "", modelID{}
	for _, id := range offered {
		if p, ok := parseModelID(id); ok && p.family == family && (best == "" || newer(p, at) > 0) {
			best, at = id, p
		}
	}
	return best
}

// Family is the family of a model id; "" for an id of another form.
func Family(id string) string {
	p, _ := parseModelID(id)
	return p.family
}

// Families are the families that have a model among offered, sorted.
func Families(offered []string) []string {
	var out []string
	for _, id := range offered {
		if f := Family(id); f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// Listed is one model of a list an agent is offered; Older: a newer one of its family is offered too.
type Listed struct {
	ID    string
	Older bool
}

// Newest is offered as a form lists it: of each family only the newest, every id of another form, and an older one only when it is set (the model the agent holds now).
func Newest(offered []string, set string) (out []Listed) {
	for _, id := range offered {
		f := Family(id)
		older := f != "" && LatestModel(f, offered) != id
		if !older || id == set {
			out = append(out, Listed{ID: id, Older: older})
		}
	}
	return out
}

// LatestChoice is the value a form or a config holds for "Latest <family>".
func LatestChoice(family string) string { return latestPrefix + family }

// ParseChoice splits what a form or a config holds into the exact model id or the family of a "Latest" choice.
func ParseChoice(s string) (model, family string) {
	s = strings.TrimSpace(s)
	if m := latestChoice.FindStringSubmatch(s); m != nil {
		return "", m[1]
	}
	return s, ""
}

// LatestName is "Latest Opus".
func LatestName(family string) string {
	if family == "" {
		return ""
	}
	return "Latest " + strings.ToUpper(family[:1]) + family[1:]
}

// NoLatestWords says why a "Latest" choice has no model on a provider.
func NoLatestWords(family, provider string) string {
	return fmt.Sprintf("No %s model is switched on for provider %s (the agent is set to %s). Add or switch one on on the provider's Models page.", strings.TrimPrefix(LatestName(family), "Latest "), provider, LatestName(family))
}

// Effective is the exact model a run created now would take: the newest of the family among offered, else the saved id.
func Effective(model, family string, offered []string) string {
	if family != "" {
		if l := LatestModel(family, offered); l != "" {
			return l
		}
	}
	return model
}

// ModelLabel is an agent's model as a page shows it.
func ModelLabel(model, family string, offered []string) string {
	if family == "" {
		return model
	}
	if l := LatestModel(family, offered); l != "" {
		return l + " (" + LatestName(family) + ")"
	}
	return LatestName(family) + " (none switched on)"
}
