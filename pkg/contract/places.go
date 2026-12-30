package contract

// The places a card will change in a project kept in git: named by the step before the first one that writes (PAR-298), compared by ops/git/gitsync.sh compare. A place is data an
// agent wrote: a file name and line numbers, never anything else.

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Place is a whole file (From 0) or its lines From to To.
type Place struct {
	Path     string
	From, To int
}

// PlacesForm is what an agent is told to hand in.
const PlacesForm = `"places": a list of what the card will change, each "path" (the whole file: also a new one), "path:N" or "path:N-M" (lines as they are on main today). ` +
	`A path is relative to the project's root and names a file, not a folder; at most 200 entries`

const (
	maxPlaces = 200
	maxPath   = 500
)

var linesRe = regexp.MustCompile(`^([0-9]{1,9})(?:-([0-9]{1,9}))?$`)

// ParsePlaces reads what an agent handed in; an error says which entry is not a place and why.
func ParsePlaces(in []string) ([]Place, error) {
	if len(in) > maxPlaces {
		return nil, fmt.Errorf("%d places: at most %d", len(in), maxPlaces)
	}
	out := make([]Place, 0, len(in))
	for i, s := range in {
		path, lines, numbered := strings.Cut(s, ":")
		p := Place{Path: path}
		why := badPath(path)
		if why == "" && numbered {
			m := linesRe.FindStringSubmatch(lines)
			if m == nil {
				why = "after the colon come line numbers, N or N-M"
			} else {
				p.From = atoi(m[1])
				p.To = p.From
				if m[2] != "" {
					p.To = atoi(m[2])
				}
				if p.From < 1 || p.To < p.From {
					why = "lines count from 1, and N-M has N not above M"
				}
			}
		}
		if why != "" {
			return nil, fmt.Errorf("places entry %d (%.80q) is not a place: %s", i+1, s, why)
		}
		out = append(out, p)
	}
	return out, nil
}

// atoi reads at most nine digits.
func atoi(s string) (n int) {
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

func badPath(p string) string {
	switch {
	case p == "" || len(p) > maxPath:
		return fmt.Sprintf("a file name of 1 to %d bytes", maxPath)
	case !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl):
		return "a file name holds no line break or other control character"
	case p[0] == '/' || p[0] == '-':
		return `a file name is relative and does not start with "-"`
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.EqualFold(seg, ".git") {
			return `a file name has no empty, ".", ".." or ".git" part`
		}
	}
	return ""
}

// CardPlaces is one card of a comparison: what it named, nothing when its places are not known.
type CardPlaces struct {
	Key    string
	Places []Place
}

// Clash is a file git cannot merge between the card compared and another one.
type Clash struct{ Card, File string }

// Comparison is what comparing the first card with the others found.
type Comparison struct {
	Folders []string // places of the first card that are no file on main
	Clashes []Clash
}

// Shared says that file is one of the project's shared lists and documents, which make no card wait: a line is a file name, a pattern of one (path.Match) or, ending in "/", a folder.
func Shared(list, file string) bool {
	for _, l := range strings.Split(list, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if strings.HasSuffix(l, "/") && strings.HasPrefix(file, l) || l == file {
			return true
		}
		if ok, _ := path.Match(l, file); ok {
			return true
		}
	}
	return false
}

// How a card's comparison ended (PlacesState.Passed); "" while it waits.
const (
	PlacesCompared = "compared"
	PlacesUnknown  = "unknown" // the step before building named none
	PlacesFailed   = "failed"  // git could not compare them
	PlacesOwner    = "owner"   // the owner started it anyway
	PlacesNoGit    = "nogit"   // the project is not kept in git: nothing to compare
)

// PlacesState is ao.cards.places: what the engine found for one placement of the card.
type PlacesState struct {
	Placement int      `json:"placement"`
	Passed    string   `json:"passed,omitempty"`
	Why       string   `json:"why,omitempty"`     // why the comparison failed
	Folders   []string `json:"folders,omitempty"` // names the card gave that are no file on main
	Waiting   []Clash  `json:"waiting,omitempty"`
}

// MergeOnly is ao.cards.merge_only: a merge conflict alone sent the card back, and since each of these steps passed only main was merged in (pkg/engine).
type MergeOnly struct {
	Placement int                  `json:"placement"`
	Head      string               `json:"head"`
	Since     int64                `json:"since"` // the newest history row when it was found: a send-back or a move after it ends it
	Steps     map[string]MergeStep `json:"steps"` // by the step's node id
}

// MergeStep is what one step passed, and what was settled by hand in the merges of main after it.
type MergeStep struct {
	Passed string `json:"passed"`
	Hand   string `json:"hand,omitempty"`
}

// MergeOnlyTitle starts the title of the card's evidence of it (kind ci_run, which is otherwise a CI result).
const MergeOnlyTitle = "Only the merge of main is new"
