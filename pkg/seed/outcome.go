package seed

import (
	"fmt"
	"strings"
)

// Outcome is what an import added and what it left as it was, by name ("agent engineer", "setting ntfy_url"); Rows and LeftRows count every row, the parts of an entity too.
type Outcome struct {
	Added, Left    []string
	Rows, LeftRows int
	ForSeed        []string // references to servers that are not in the files (the install's), left out
	ListDiffers    []string // SSH servers that stay as they are although the file's list of allowed commands differs
	Retired        []Newer  // workflows written as the files hold them although they break a rule newer than them (graph.SplitRetired)
}

// Newer is one such workflow and what a save of it would now say.
type Newer struct {
	Workflow string
	Rules    []string
}

func (n Newer) String() string { return n.Workflow + " (" + strings.Join(n.Rules, "; ") + ")" }

func (o Outcome) String() string {
	out := fmt.Sprintf("added %d rows, left %d that exist", o.Rows, o.LeftRows)
	if len(o.ForSeed) > 0 {
		out += "; left out, as the files do not hold the server (an install's, which `ao seed` or `ao memory seed` makes on this box): " + strings.Join(o.ForSeed, ", ")
	}
	if len(o.ListDiffers) > 0 {
		out += "; the list of allowed commands differs and was not changed (change it on the server's page): " + strings.Join(o.ListDiffers, ", ")
	}
	if len(o.Retired) > 0 {
		out += "; written as the files hold them, although saving them now would be refused: " + o.Newer()
	}
	return out
}

// Newer lists the workflows of Retired with their rules.
func (o Outcome) Newer() string {
	var all []string
	for _, n := range o.Retired {
		all = append(all, n.String())
	}
	return strings.Join(all, ", ")
}
