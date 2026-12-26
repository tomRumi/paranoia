package environment

import (
	"encoding/json"
	"fmt"
)

// Record is a plan as the grant writes it on the run (runs.plan): JSON of names and ids, never a secret's value.
func Record(p RunPlan) []byte {
	raw, _ := json.Marshal(p) // a RunPlan holds only strings, numbers and lists of them: it always marshals
	return raw
}

// ReadRecord reads runs.plan. A run started before plans were recorded has none (raw is NULL): ok is false, and the caller says so in words, never "no tools".
func ReadRecord(raw []byte) (p RunPlan, ok bool, err error) {
	if len(raw) == 0 || string(raw) == "null" {
		return RunPlan{}, false, nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return RunPlan{}, false, fmt.Errorf("the plan recorded on the run cannot be read: %w", err)
	}
	return p, true, nil
}

// Recorded is what the run page reads of a run: the plan its grant recorded, or none (Plan nil: the run started before plans were recorded), what it received (Received nil:
// nothing recorded yet, or a run from before), with the number of the environment version it started with and its project, for the words and links.
type Recorded struct {
	Plan       *RunPlan
	Received   *Received
	EnvVersion int
	Project    string
	Ended      bool // the run has ended: a harness half still missing is then "did not report", never "not yet"
	LogDeleted bool // what the run said and got was deleted with its session: the run page shows no "What this run got"
}
