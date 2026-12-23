// Package decision is the one form of a question put to the owner: what is decided, why now, the options with what each leads to, and the one recommended. The broker checks it, the engine
// keeps and answers it, the run's brief words the duty from it and the pages draw it.
package decision

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Where an option of a gate leads.
const (
	GoOn     = "go_on"
	SendBack = "send_back"
)

// Option is one answer the owner can pick.
type Option struct {
	Label       string `json:"label"`
	Consequence string `json:"consequence,omitempty"`
	Pros        string `json:"pros,omitempty"`
	Cons        string `json:"cons,omitempty"`
	CostRisk    string `json:"cost_risk,omitempty"`
	Undo        string `json:"undo,omitempty"`
	LeadsTo     string `json:"leads_to,omitempty"` // at a gate only: go_on or send_back
}

// Decision is stored as one JSON object in an options column.
type Decision struct {
	What        string   `json:"what,omitempty"`
	Why         string   `json:"why,omitempty"`
	Options     []Option `json:"options,omitempty"`
	Recommended string   `json:"recommended,omitempty"` // the label of one option
	Reason      string   `json:"reason,omitempty"`      // why that one
}

// Line makes a label one plain line. A form posts it back as a button's value, where a browser rewrites line breaks, so any other label could never be picked.
func Line(s string) string { return strings.Join(strings.Fields(s), " ") }

// UnmarshalJSON keeps a label a Line wherever an option is read: from a tool call, a result or a column.
func (o *Option) UnmarshalJSON(b []byte) error {
	type plain Option
	err := json.Unmarshal(b, (*plain)(o))
	o.Label = Line(o.Label)
	return err
}

// UnmarshalJSON does the same for the label the recommendation names.
func (d *Decision) UnmarshalJSON(b []byte) error {
	type plain Decision
	err := json.Unmarshal(b, (*plain)(d))
	d.Recommended = Line(d.Recommended)
	return err
}

// Parse reads what an options column holds: a decision, or the older list of plain words (the engine's own questions keep it). Anything else is an empty decision.
func Parse(raw []byte) Decision {
	var words []string
	if json.Unmarshal(raw, &words) == nil {
		var d Decision
		for _, w := range words {
			d.Options = append(d.Options, Option{Label: Line(w)})
		}
		return d
	}
	var d Decision
	if json.Unmarshal(raw, &d) != nil {
		return Decision{}
	}
	return d
}

// Option is the option with this label.
func (d Decision) Option(label string) (Option, bool) {
	for _, o := range d.Options {
		if o.Label == label {
			return o, true
		}
	}
	return Option{}, false
}

// Labels are the options' labels, in order.
func (d Decision) Labels() []string {
	var out []string
	for _, o := range d.Options {
		out = append(out, o.Label)
	}
	return out
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// Missing names every part the decision lacks; none means it is whole. gate asks for where each option leads.
func (d Decision) Missing(gate bool) []string {
	var out []string
	need := func(v, name string) {
		if blank(v) {
			out = append(out, name)
		}
	}
	need(d.What, "what")
	need(d.Why, "why")
	if n := len(d.Options); n < 2 || n > 4 {
		out = append(out, fmt.Sprintf("options (two to four, you gave %d)", n))
	}
	seen := map[string]bool{}
	goes := false
	for i, o := range d.Options {
		at := fmt.Sprintf("option %d: ", i+1)
		need(o.Label, at+"label")
		if seen[o.Label] && !blank(o.Label) {
			out = append(out, at+"label (another option has the same)")
		}
		seen[o.Label] = true
		need(o.Consequence, at+"consequence")
		need(o.Pros, at+"pros")
		need(o.Cons, at+"cons")
		need(o.CostRisk, at+"cost_risk")
		need(o.Undo, at+"undo")
		if gate && o.LeadsTo != GoOn && o.LeadsTo != SendBack {
			out = append(out, at+"leads_to ("+GoOn+" or "+SendBack+")")
		}
		goes = goes || o.LeadsTo == GoOn
	}
	if _, ok := d.Option(d.Recommended); !ok || blank(d.Recommended) {
		out = append(out, "recommended (the label of one of the options)")
	}
	need(d.Reason, "reason (why that option is recommended)")
	if gate && !goes {
		out = append(out, "an option with leads_to "+GoOn)
	}
	return out
}

// Format words the whole form for an agent. A run that started before the duty was written in its brief learns it from a refusal that carries these words.
func Format(gate bool) string {
	leads := ""
	if gate {
		leads = ", leads_to (" + GoOn + ": the work passes the gate; " + SendBack + ": it goes back to be changed). At least one option has leads_to " + GoOn
	}
	return "what (what is decided), why (why now), options (two to four, each with label, consequence, pros, cons, cost_risk, undo" + leads +
		"), recommended (the label of one option) and reason (why that one). Write plain words the owner understands, without file names or line numbers. " +
		"Say who does each thing by name (the owner by login name, the engineer, the deputy-owner, Paranoia), never I, you or we. " +
		"Offer real alternatives only: with one sound way, offer a yes and a no with the consequences of both"
}

// Answer words what the owner said: the option picked, the note, or words of their own.
func Answer(label, note string) string {
	note = strings.TrimSpace(note)
	switch {
	case label == "":
		return note
	case note == "":
		return label
	}
	return label + "\nNote: " + note
}
