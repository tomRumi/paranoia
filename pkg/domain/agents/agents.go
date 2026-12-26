// Package agents is the domain of an agent's instructions and Config (design v3 M5): the version types, the rules a Config must meet and the repository ports the store and the in-memory
// fake implement. It imports only the standard library, pkg/contract and the integrations domain (history rows, the unit-of-work guard).
package agents

import (
	"cmp"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// Version is one saved version of an agent: its instructions and its Config.
type Version struct {
	AgentID                int64
	Name                   string
	Version                int
	Instructions           string
	ProviderID             int64
	Provider               string
	Model, Effort, Harness string
	ModelFamily            string // "" = Model is the agent's choice; else the choice is "Latest <family>" (latest.go) and Model is the newest id when the version was saved
	SubagentModel          string // the model the Claude harness gives the engineer's subagents; "" = none (same provider as Model)
	MaxTurns               int    // 0: no turn cap
	Skills                 []string
	Permissions            contract.Perms
	SkillWrite             bool
	// The agent's reach (slice 10), the owner's alone to set (service SaveReach; never the Config form and never the deputy-owner's gateway). OpenWeb: its runs may reach the open web.
	// AcceptTokenExposure: the owner accepts that the agent's subscription token is inside an open-web container, where the agent could read it and send it out. NoToolServers: its runs
	// get no tool server, memory or credential file, whatever the environment lists. Browser: its runs start under the browser's seccomp profile (Chromium's own sandbox).
	OpenWeb, AcceptTokenExposure, NoToolServers, Browser bool
	Note                                                 string
}

// Choice is the Config form's value for the version's model: what to post back to keep it as it is.
func (v Version) Choice() string {
	if v.ModelFamily != "" {
		return LatestChoice(v.ModelFamily)
	}
	return v.Model
}

// Provider is a model provider as the Config rules see it.
type Provider struct {
	ID      int64
	Name    string
	Auth    string // how a harness signs in to it (providers.auth)
	Enabled bool
}

// Harness is the current version of an installed harness: whether it passed its contract test, and the sign-in kinds its manifest accepts (none listed: any).
type Harness struct {
	Proven bool
	Auth   []string
}

// HarnessOpt is one proven harness the Config form offers; Works says it accepts the chosen provider's sign-in kind, Named that its manifest lists that kind (not merely any), On that
// it is the one picked.
type HarnessOpt struct {
	Name, Version    string
	Works, Named, On bool
}

// VersionRow is one line of a version list.
type VersionRow struct {
	Version int
	Who, At string
	Note    string
}

// Facts are what a Config is held against, read by the service: its provider, the models the provider offers, who else owns the subagent model, the harness (nil: not installed).
type Facts struct {
	Provider       Provider
	Offered        []string
	SubagentOwners string // the providers that list the subagent model, for the refusal's words; "" = none
	Harness        *Harness
}

// Efforts are the effort levels a Config may carry, in the order the form lists them.
var Efforts = []string{"low", "medium", "high", "max"}

// CleanText is a pasted instruction text as stored: line ends are \n and the ends are trimmed.
func CleanText(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }

// Check is the rules a Config must meet, in words: the provider is enabled, it offers the model, the harness is installed, proven, and accepts the provider's sign-in kind (design 8.1:
// pi bearer and none; claude anthropic_oauth and anthropic_key) — the same rule as readiness, so a bad pair is refused here and never reaches a run.
func (v Version) Check(f Facts) error {
	if !f.Provider.Enabled {
		return contract.Refuse(422, "Provider %s is switched off.", f.Provider.Name)
	}
	if !slices.Contains(f.Offered, v.Model) {
		return contract.Refuse(422, "Provider %s has no enabled model %q. Pick one of its models.", f.Provider.Name, v.Model)
	}
	if v.SubagentModel != "" && !slices.Contains(f.Offered, v.SubagentModel) {
		other := ""
		if f.SubagentOwners != "" {
			other = " It belongs to " + f.SubagentOwners + "."
		}
		return contract.Refuse(422, "The subagent model %q is not an enabled model of provider %s.%s A run uses one provider, so its subagents take a model of the same one; leave it empty for none.", v.SubagentModel, f.Provider.Name, other)
	}
	if !slices.Contains(Efforts, v.Effort) {
		return contract.Refuse(422, "Effort must be low, medium, high or max.")
	}
	if v.MaxTurns < 0 {
		return contract.Refuse(422, "Max turns is a positive number, or empty for no turn cap.")
	}
	h := f.Harness
	if h == nil {
		return contract.Refuse(422, "The harness %q is not installed.", v.Harness)
	}
	if !h.Proven {
		return contract.Refuse(422, "Harness %s has not passed its contract test; an agent cannot use it yet.", v.Harness)
	}
	if integrations.Accepts(h.Auth, f.Provider.Auth) {
		return nil
	}
	return contract.Refuse(422, "Harness %s cannot use provider %s: it accepts %s, the provider uses %s. Pick another provider or harness.", v.Harness, f.Provider.Name, strings.Join(h.Auth, ", "), f.Provider.Auth)
}

// PickHarness marks the harness the form shows picked: keep, the one the form has now. With follow (the owner just picked a provider) the harness follows the provider: keep stays when it
// works with the provider's sign-in kind, else the first harness that names it is picked, else the first that accepts any. A provider no harness works with leaves keep, and save says why.
func PickHarness(all []HarnessOpt, keep string, follow bool) []HarnessOpt {
	first, named, keepWorks := "", "", false
	for _, x := range all {
		if x.Works && first == "" {
			first = x.Name
		}
		if x.Named && named == "" {
			named = x.Name
		}
		keepWorks = keepWorks || (x.Works && x.Name == keep)
	}
	pick := keep
	first = cmp.Or(named, first)
	if follow && !keepWorks && first != "" {
		pick = first
	}
	out := slices.Clone(all)
	for i := range out {
		out[i].On = out[i].Name == pick
	}
	return out
}

// PermsForm is the matrix as the Config form posts it: Fields[name] is ro or rw (anything else is ro); Actions[name] is a hidden "off" and a checkbox "on", so an action is on when "on" is
// among its values. A key the form does not carry is absent.
type PermsForm struct {
	Fields  map[string]string
	Actions map[string][]string
}

// Apply reads the form over prev: a key the form does not carry keeps the value it had, only the keys present change.
func (f PermsForm) Apply(prev contract.Perms) contract.Perms {
	p := contract.Perms{Fields: map[string]string{}, Actions: map[string]bool{}}
	for _, k := range contract.PermFields {
		p.Fields[k] = prev.Fields[k]
		if v, ok := f.Fields[k]; ok {
			p.Fields[k] = "ro"
			if v == "rw" {
				p.Fields[k] = "rw"
			}
		}
	}
	for _, k := range contract.PermActions {
		p.Actions[k] = prev.Actions[k]
		if v, ok := f.Actions[k]; ok {
			p.Actions[k] = slices.Contains(v, "on")
		}
	}
	return p
}
