// Package actions is the deputy-owner's one gateway onto the owner's service layer. A registry of named actions, each calling exactly one method of a service (the service the owner's page
// calls for the same button), with the deputy-owner's actor id; the service writes its own history row, so attribution is the one path every change takes. An action sits in a class, and
// a class is behind a switch the owner sets on /settings/deputy (settings deputy_may_<class>, off until set), read at every call. The one class with no switch is moves (moves.go):
// the workflow decides those. The registry is built here, in code: what is not in it
// cannot be called, and the secrets, the unattended-OAuth switch, notifications, the config repository, the never list and every merge are not; Update Paranoia is, in its own class (updates).
package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"agent_orchestrator/pkg/contract"
)

// Done is what an action did: Summary is one line for the owner's ping and the deputy-owner's answer, Result is what the service returned (nil: nothing), Path the owner's page that shows it.
type Done struct {
	Summary string
	Result  any
	Path    string
}

// Action is one entry of the registry.
type Action struct {
	Name, Description string
	Schema            string // JSON schema of the input
	Class             string // the switch it sits behind: a name of config.DeputyClasses, or ClassMoves, which has none
	Calls             string // the one service method it calls, as Service.Method (a read composes nothing else the policy does not also read)
	Read              bool   // changes nothing: no ping
	// Target is what the input aims at, read from the decoded input; the gateway's policy judges it before Run.
	Target func(in json.RawMessage) (Target, error)
	Run    func(ctx context.Context, by contract.ActorID, in json.RawMessage) (Done, error)
	// Widens says what this input would give the deputy-owner that it does not have, in words (widening.go); nil: the action cannot.
	Widens func(ctx context.Context, in json.RawMessage) (string, error)
	// Changes says what this input would change, in words, for the owner who confirms it; nil: the call is shown as it is.
	Changes func(ctx context.Context, in json.RawMessage) ([]string, error)
}

// runFn is what an action does with its input once the policy has passed it.
type runFn = func(ctx context.Context, by contract.ActorID) (Done, error)

// act makes an action whose input is a T, read strictly (a field the action does not know is refused, so a misspelt field is not silently dropped). decl is the one place that reads
// the input: it names the target the input aims at and the call that does it.
func act[T any](name, class, calls, desc, schema string, decl func(in T) (Target, runFn)) Action {
	parse := func(raw json.RawMessage) (Target, runFn, error) {
		var in T
		if len(bytes.TrimSpace(raw)) == 0 {
			raw = json.RawMessage("{}")
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(&in); err != nil {
			return Target{}, nil, contract.Refuse(400, "the input of %s is not what it takes: %v", name, err)
		}
		t, run := decl(in)
		return t, run, nil
	}
	return Action{Name: name, Class: class, Calls: calls, Description: desc, Schema: schema,
		Target: func(raw json.RawMessage) (Target, error) { t, _, err := parse(raw); return t, err },
		Run: func(ctx context.Context, by contract.ActorID, raw json.RawMessage) (Done, error) {
			_, run, err := parse(raw)
			if err != nil {
				return Done{}, err
			}
			return run(ctx, by)
		}}
}

// read is an action that changes nothing: the owner is not pinged for it.
func read[T any](name, class, calls, desc, schema string, decl func(in T) (Target, runFn)) Action {
	a := act(name, class, calls, desc, schema, decl)
	a.Read = true
	return a
}

// Registry is every action, from the services it calls.
func Registry(s Services) []Action {
	var all []Action
	for _, f := range []func(Services) []Action{workflowActions, agentActions, environmentActions, projectActions, limitActions, brakeActions, integrationActions, cardActions, moveActions, setupActions, updateActions, scheduleActions} {
		all = append(all, f(s)...)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	return all
}

// Gateway runs actions for the deputy-owner.
type Gateway struct {
	Actions []Action
	// On says whether a class is delegated (settings deputy_may_<class>, read at the call).
	On func(ctx context.Context, class string) (bool, error)
	// Policy judges every action's target before it runs (PolicyOf); none: every action is refused.
	Policy Policy
	// Ping tells the owner that an action was done (ntfy, through the broker). Its failure never undoes the action; it is logged.
	Ping func(ctx context.Context, title, text string) error
	Logf func(format string, a ...any)
}

func (g *Gateway) find(name string) (Action, bool) {
	for _, a := range g.Actions {
		if a.Name == name {
			return a, true
		}
	}
	return Action{}, false
}

// Reads says whether the named action only reads (a list or a check of state, no change): an attended run's call of it is not held.
func (g *Gateway) Reads(name string) bool {
	a, ok := g.find(name)
	return ok && a.Read
}

// ClassOf is the class of the named action; false for an action that is none.
func (g *Gateway) ClassOf(name string) (string, bool) {
	a, ok := g.find(name)
	return a.Class, ok
}

// Do runs one action as `by` (the deputy-owner): an unknown action and a class that is switched off are refused before any service is called; a refusal of the service is its words.
func (g *Gateway) Do(ctx context.Context, by contract.ActorID, name string, in json.RawMessage) (string, error) {
	a, ok := g.find(name)
	if !ok {
		return "", contract.Refuse(404, "refused: there is no action %q; list_actions lists the ones there are", name)
	}
	on, err := g.on(ctx, a.Class)
	if err != nil {
		return "", fmt.Errorf("the switch of the %s actions could not be read: %v", a.Class, err)
	}
	if !on {
		return "", contract.Refuse(403, "refused: the owner has not delegated the %s actions to the deputy-owner (setting deputy_may_%s is off). The owner turns it on at /settings/deputy.", a.Class, a.Class)
	}
	if err := g.judge(ctx, a, in); err != nil {
		return "", err
	}
	d, err := a.Run(ctx, by, in)
	if err != nil {
		return "", err
	}
	if !a.Read {
		g.ping(ctx, a, d)
	}
	return answer(d), nil
}

// on says whether the owner lets the class be called at all; the moves have no switch.
func (g *Gateway) on(ctx context.Context, class string) (bool, error) {
	if class == ClassMoves {
		return true, nil
	}
	return g.On(ctx, class)
}

// judge reads the action's target from its input and asks the one policy.
func (g *Gateway) judge(ctx context.Context, a Action, in json.RawMessage) error {
	if g.Policy == nil {
		return contract.Refuse(403, "refused: this gateway has no policy for what the deputy-owner may touch")
	}
	if a.Target == nil {
		return contract.Refuse(403, "refused: the action %s declares no target", a.Name)
	}
	t, err := a.Target(in)
	if err != nil {
		return err
	}
	return g.Policy(ctx, t)
}

func (g *Gateway) ping(ctx context.Context, a Action, d Done) {
	if g.Ping == nil {
		return
	}
	text := d.Summary
	if d.Path != "" {
		text += "\nSee " + d.Path + " (its history lists the change)."
	}
	if err := g.Ping(ctx, "Deputy-owner: "+a.Name, text); err != nil && g.Logf != nil {
		g.Logf("deputy action %s done; the owner's ping failed: %v", a.Name, err)
	}
}

func answer(d Done) string {
	if d.Result == nil {
		return d.Summary
	}
	b, err := json.MarshalIndent(d.Result, "", " ")
	if err != nil {
		return d.Summary
	}
	return d.Summary + "\n" + string(b)
}

// Listed is one action as list_actions shows it.
type Listed struct {
	Action      string          `json:"action"`
	Description string          `json:"description"`
	Class       string          `json:"class"`
	Switch      string          `json:"switch"`
	On          bool            `json:"on"`
	Input       json.RawMessage `json:"input"`
}

// List is every action with its input schema, its class and whether the class is switched on now.
func (g *Gateway) List(ctx context.Context) ([]Listed, error) {
	var out []Listed
	for _, a := range g.Actions {
		on, err := g.on(ctx, a.Class)
		if err != nil {
			return nil, err
		}
		sw := "deputy_may_" + a.Class
		if a.Class == ClassMoves {
			sw = "none: the workflow's Who may move what decides"
		}
		out = append(out, Listed{a.Name, a.Description, a.Class, sw, on, json.RawMessage(a.Schema)})
	}
	return out, nil
}
