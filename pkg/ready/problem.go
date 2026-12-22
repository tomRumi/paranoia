// Package ready is the readiness check (design 10.1): nothing starts until its tools, logins and history are proven. A finding is a Problem with a class, because the two
// classes end differently: an ENVIRONMENT problem comes back by itself (the card waits and is asked again), a CONFIGURATION problem needs a person or an agent (the card is
// Blocked INFRA, in words, and Re-run follows the fix).
package ready

import "time"

// Class says how a problem ends.
type Class string

const (
	Environment   Class = "environment"
	Configuration Class = "configuration"
)

// Problem is one thing found wrong, in words a person can act on.
type Problem struct {
	Code  string `json:"code"`  // stable: provider_auth, provider_down, mcp_down, mcp_missing_tool, secret_missing ...
	Class Class  `json:"class"` // environment or configuration
	Text  string `json:"text"`  // the sentence the card shows, naming what is wrong (the provider, the server, the secret by name)
	// Provider is set when the provider is the cause of an environment problem (429, 529, 5xx): the board chip then names it and the retry time.
	Provider string        `json:"provider,omitempty"`
	RetryIn  time.Duration `json:"retry_in_ns,omitempty"`
	// Fix is the page where a configuration problem is fixed, when it is not the project's Settings (the board's default for an INFRA block): the card links to it.
	Fix *Fix `json:"fix,omitempty"`
}

// Fix is a link to the page that fixes a problem: its address in the GUI and the button's words.
type Fix struct {
	Href  string `json:"href"`
	Label string `json:"label"`
}

// Report is the answer of one readiness check.
type Report struct {
	Ready    bool      `json:"ready"`
	Problems []Problem `json:"problems"`
	Checked  []string  `json:"checked,omitempty"` // what was actually checked: an empty list of problems with nothing checked is not "ready"
}

// Add records a problem and clears Ready.
func (r *Report) Add(p Problem) { r.Ready = false; r.Problems = append(r.Problems, p) }

// Worst is the class that decides the ending: any configuration problem makes the whole report a configuration problem (a person must act anyway); Environment when all
// problems are environmental; "" when there are none.
func (r *Report) Worst() Class {
	var w Class
	for _, p := range r.Problems {
		if p.Class == Configuration {
			return Configuration
		}
		w = Environment
	}
	return w
}

// FixOf is the page of the first finding that names one (nil: none does): the one link of a stop, recorded with the block whether the block came at once (a configuration
// finding) or after a streak of environment findings.
func (r Report) FixOf() *Fix {
	for _, p := range r.Problems {
		if p.Fix != nil {
			return p.Fix
		}
	}
	return nil
}

// ProblemError is an error that carries the Problem behind it, for a caller that acts on its class: the launcher knows that the broker did not open a run's socket (the broker is
// down: it comes back by itself), and that a grant names a secret no run may have (a person must fix the configuration). The engine turns it into the same waiting or Blocked as any
// other finding of a readiness check.
type ProblemError struct{ Problem Problem }

func (e *ProblemError) Error() string { return e.Problem.Text }
