package integrations

import (
	"fmt"
	"slices"
	"strings"
)

// ObjectKind is what a Remove acts on: the five integrations and a provider's model.
type ObjectKind string

// The objects a Remove takes away, and (as Holder.Needs) the kind of replacement a holder asks for.
const (
	ObjToolServer  ObjectKind = "tool_server"
	ObjSkillSource ObjectKind = "skill_source"
	ObjProvider    ObjectKind = "provider"
	ObjModel       ObjectKind = "model" // a provider's model, named "<provider>/<model>"
	ObjCredential  ObjectKind = "credential"
	ObjCodeHost    ObjectKind = "code_host"
)

// Holder is something that holds an object: it names the object, and what Remove does to it. Releasable: Remove writes a new version of the holder without the object (a list
// membership), or with Needs's replacement (a required dependency). A holder that is neither releasable nor asks for a replacement says why in Why; Remove is not offered while one is left.
type Holder struct {
	Use
	Releasable bool
	Needs      ObjectKind // non-empty: it cannot work without one, and the replacement is of this kind
	Why        string
}

// Removal is what a Remove of one object faces: who holds it, and the runs that are going and use it (they refuse the Remove; a run keeps the rows it started on).
type Removal struct {
	Kind    ObjectKind
	Name    string
	Holders []Holder
	Live    []Use
}

// Replacements are the owner's picks for the holders that need one, by the kind of the replacement: "<provider>/<model>" for a model, else the name.
type Replacements map[ObjectKind]string

// Classify splits the uses of an object into the runs that are going and the holders, each with what Remove does to it.
func Classify(obj ObjectKind, name string, uses []Use) Removal {
	r := Removal{Kind: obj, Name: name}
	for _, u := range uses {
		if u.Kind == UseLiveRun {
			r.Live = append(r.Live, u)
			continue
		}
		r.Holders = append(r.Holders, holderOf(obj, u))
	}
	return r
}

// holderOf is the one table of what a holder of each kind of object can do without it.
func holderOf(obj ObjectKind, u Use) Holder {
	h := Holder{Use: u}
	switch {
	case obj == ObjToolServer && (u.Kind == UseEnvironment || u.Kind == UseTarget), obj == ObjSkillSource && (u.Kind == UseAgent || u.Kind == UseProject),
		obj == ObjCredential && u.Kind == UseEnvFile:
		h.Releasable = true
	case obj == ObjCodeHost && u.Kind == UseCodeHost: // a project on the host keeps working only on a host: its repository moves to the one picked
		h.Needs = ObjCodeHost
	case obj == ObjToolServer && u.Kind == UseSlot:
		h.Needs = ObjToolServer
	case (obj == ObjProvider || obj == ObjModel) && u.Kind == UseAgent:
		h.Needs = ObjModel
	case obj == ObjCredential && (u.Kind == UseProvider || u.Kind == UseCodeHost || u.Kind == UseToolServer || u.Kind == UseSkillSource):
		h.Needs = ObjCredential
	case u.Kind == UseArchivedAgent:
		h.Why = "the agent is archived and nothing writes an archived agent: unarchive it and Remove again, or move it first"
	case u.Kind == UseConnector:
		h.Why = "a connector configured by hand names it: take it out of that project's settings first"
	default:
		h.Why = "nothing here can release a " + string(u.Kind)
	}
	return h
}

// Open is the holders that stop a Remove with the picks rep: those that cannot be released, and those that need a replacement rep does not give.
func (r Removal) Open(rep Replacements) []Holder {
	var out []Holder
	for _, h := range r.Holders {
		if !h.Releasable && (h.Needs == "" || rep[h.Needs] == "") {
			out = append(out, h)
		}
	}
	return out
}

// CannotRemove is the refusal of a Remove: a run that is going, or holders that cannot be released and need a replacement not given. Each is named with its page.
type CannotRemove struct {
	Removal
	Open []Holder
}

// Code makes it a 409 for the page.
func (e *CannotRemove) Code() int { return 409 }

func (e *CannotRemove) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s cannot be removed yet.", strings.ReplaceAll(string(e.Kind), "_", " "), e.Name)
	if len(e.Live) > 0 {
		var who []string
		for _, u := range e.Live {
			who = append(who, "run "+u.Name)
		}
		fmt.Fprintf(&b, " A run that is going uses it: %s; remove it when the run has ended.", strings.Join(who, ", "))
	}
	for _, h := range e.Open {
		if h.Needs != "" {
			fmt.Fprintf(&b, " %s %s needs another %s: pick one.", h.Kind, h.Name, strings.ReplaceAll(string(h.Needs), "_", " "))
		} else {
			fmt.Fprintf(&b, " %s %s holds it: %s.", h.Kind, h.Name, h.Why)
		}
	}
	return b.String() + " Nothing was removed."
}

// Refuse is the CannotRemove for the picks rep, or nil when the Remove may go on.
func (r Removal) Refuse(rep Replacements) error {
	if open := r.Open(rep); len(r.Live) > 0 || len(open) > 0 {
		return &CannotRemove{Removal: r, Open: open}
	}
	return nil
}

// Kinds is the replacement kinds the holders ask for, in a stable order: what the dialog shows a picker for.
func (r Removal) Kinds() []ObjectKind {
	var out []ObjectKind
	for _, h := range r.Holders {
		if h.Needs != "" && !slices.Contains(out, h.Needs) {
			out = append(out, h.Needs)
		}
	}
	slices.Sort(out)
	return out
}
