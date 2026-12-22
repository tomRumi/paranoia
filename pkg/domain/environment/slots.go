package environment

import (
	"encoding/json"
	"fmt"
	"sort"
)

// TargetSlot is the slot the templates name for the system a project works on (its running site or service): an rw step on it needs a restore point (graph BindCheck), and an
// ro run is not started on a target server with no tool classed read (the broker). The name is the templates' vocabulary.
const TargetSlot = "target"

// NoneAnswer is how env_versions.slots stores the answer "this project has none".
const NoneAnswer = "none"

// ParseSlots reads env_versions.slots: slot -> a positive server id, or the string NoneAnswer. An entry of any other shape is an error, never a silent answer.
func ParseSlots(raw []byte) (map[string]SlotAnswer, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("the slot answers cannot be read: %w", err)
	}
	out := make(map[string]SlotAnswer, len(m))
	for slot, v := range m {
		var id int64
		var s string
		switch {
		case json.Unmarshal(v, &id) == nil && id > 0:
			out[slot] = SlotAnswer{Server: id}
		case json.Unmarshal(v, &s) == nil && s == NoneAnswer:
			out[slot] = SlotAnswer{None: true}
		default:
			return nil, fmt.Errorf("the slot %s is answered with %s, which is neither a server id nor %q", slot, v, NoneAnswer)
		}
	}
	return out, nil
}

// SlotsJSON is the env_versions.slots value of answers (ParseSlots reads it back): a server as its id, None as NoneAnswer. An answer that is neither is left out.
func SlotsJSON(answers map[string]SlotAnswer) []byte {
	m := map[string]any{}
	for slot, a := range answers {
		switch {
		case a.Server > 0:
			m[slot] = a.Server
		case a.None:
			m[slot] = NoneAnswer
		}
	}
	b, _ := json.Marshal(m)
	return b
}

// Answered are the slots that have an answer, a server or None: what binding counts as filled (graph BindCheck). What cannot be read answers nothing.
func Answered(raw []byte) map[string]bool {
	answers, _ := ParseSlots(raw)
	out := make(map[string]bool, len(answers))
	for slot := range answers {
		out[slot] = true
	}
	return out
}

// AnsweredBy is Answered for binding when the project has targets: the slot TargetSlot is answered by having a target, or by None; a server it names (the answer a project had before
// targets, kept as it was) answers nothing, as no run reads it.
func AnsweredBy(raw []byte, targets int) map[string]bool {
	out := Answered(raw)
	answers, _ := ParseSlots(raw)
	if a, ok := answers[TargetSlot]; ok && a.Server > 0 {
		delete(out, TargetSlot)
	}
	if targets > 0 {
		out[TargetSlot] = true
	}
	return out
}

// SlotNames are the answered slots, sorted.
func SlotNames(answers map[string]SlotAnswer) []string {
	out := make([]string, 0, len(answers))
	for slot := range answers {
		out = append(out, slot)
	}
	sort.Strings(out)
	return out
}
