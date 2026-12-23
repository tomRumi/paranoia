package integrations

// The models of a provider (Resources → Models, moved from Setup): the module's list and limits, and the owner's changes, each with a history row.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// ReadModels is the provider's own list of models (the module's models verb), with words when it is only the module's starting list. The owner ticks which to add (AddModels).
func (s *Providers) ReadModels(ctx context.Context, name string) (integrations.ModelsAnswer, error) {
	var a integrations.ModelsAnswer
	if err := s.call(ctx, name, "models", nil, &a); err != nil {
		return a, err
	}
	return a, nil
}

// ModelInfo is one model's limits from the provider (the module's model_info verb); Problem says why they are not known.
func (s *Providers) ModelInfo(ctx context.Context, name, model string) (integrations.ModelInfoAnswer, error) {
	var a integrations.ModelInfoAnswer
	model = strings.TrimSpace(model)
	if model == "" || strings.ContainsAny(model, " \t\r\n") {
		return a, contract.Refuse(422, "The model id is the provider's own id, with no spaces.")
	}
	return a, s.call(ctx, name, "model_info", map[string]any{"model": model}, &a)
}

func (s *Providers) call(ctx context.Context, name, verb string, in map[string]any, into any) error {
	if s.Broker == nil {
		return s.noBroker()
	}
	p, err := s.UoW.Read().Providers().Get(ctx, name)
	if err != nil {
		return err
	}
	if p.Module == "" {
		return contract.Refuse(409, "%s was added by hand, before provider modules: no module answers for it. Type the models and their limits.", name)
	}
	out, err := s.Broker.ProviderCall(ctx, name, verb, in)
	if err != nil {
		return contract.Refuse(502, "The module %s did not answer %s: %s", p.Module, verb, strings.TrimSuffix(err.Error(), "."))
	}
	return json.Unmarshal(out, into)
}

// AddModels adds the ticked models (from ReadModels, or typed) to the provider, enabled (one switched off stays off), each with the limits given; one already there gets the new limits. One history row.
func (s *Providers) AddModels(ctx context.Context, by int64, name string, ms []integrations.ModelSpec) error {
	if len(ms) == 0 {
		return contract.Refuse(422, "Tick at least one model.")
	}
	var ids []string
	for _, m := range ms {
		if err := checkModel(m); err != nil {
			return err
		}
		ids = append(ids, m.ID)
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		p, err := r.Providers().Get(ctx, name)
		if err != nil {
			return err
		}
		for _, m := range ms {
			// a model the owner switched off stays off: adding it again only refreshes its limits
			off := slices.ContainsFunc(p.Models, func(x integrations.Model) bool { return x.ID == m.ID && !x.Enabled })
			if err := r.Providers().PutModel(ctx, p.ID, integrations.Model{ID: m.ID, ContextTokens: m.ContextTokens, MaxOutputTokens: m.MaxOutputTokens, Vision: m.Vision, Enabled: !off}); err != nil {
				return err
			}
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "model.add", Link: "/integrations/providers/" + name + "/models",
			Summary: fmt.Sprintf("provider %s: models %s added or refreshed", name, strings.Join(ids, ", "))})
	})
}

func checkModel(m integrations.ModelSpec) error {
	if m.ID == "" || len(m.ID) > 200 || strings.ContainsAny(m.ID, " \t\r\n") {
		return contract.Refuse(422, "The model id is the provider's own id, with no spaces (for example vendor/model-name).")
	}
	if m.ContextTokens < 0 || m.MaxOutputTokens < 0 || m.ContextTokens > 10000000 || m.MaxOutputTokens > 10000000 {
		return contract.Refuse(422, "Context tokens and the largest answer are whole numbers from 1 to 10000000, or empty when not known.")
	}
	return nil
}

// ModelChange is one change to one model of a provider on the models page.
type ModelChange struct {
	Action                         string // add | edit | refresh | enable | disable | remove
	Model                          string
	ContextTokens, MaxOutputTokens int  // add, edit: what the owner typed (0 = not known); add with both 0 asks the module's model_info
	Vision                         bool // add
}

// ChangeModel does one change to a model of the provider (the models page, moved from Setup) with its history row, in one unit of work. add refuses a model the provider
// already has; edit sets what the owner typed (0 = not known); refresh asks the module's model_info and keeps a value it does not give; enable and disable switch it (the agent
// config editor offers the enabled ones); remove refuses a model an agent version holds (it keeps it for its history). The Claude module answers model_info for a subscription
// token from its known models: the token is not sent anywhere.
func (s *Providers) ChangeModel(ctx context.Context, by int64, name string, c ModelChange) error {
	c.Model = strings.TrimSpace(c.Model)
	if err := checkModel(integrations.ModelSpec{ID: c.Model, ContextTokens: c.ContextTokens, MaxOutputTokens: c.MaxOutputTokens}); err != nil {
		return err
	}
	switch c.Action {
	case "add":
		if c.ContextTokens == 0 && c.MaxOutputTokens == 0 && s.Broker != nil {
			if mi, err := s.ModelInfo(ctx, name, c.Model); err == nil && mi.Problem == "" {
				c.ContextTokens, c.MaxOutputTokens = mi.ContextTokens, mi.MaxOutputTokens
			} // the provider cannot say: the add goes on, the fields stay empty (not known)
		}
	case "refresh":
		mi, err := s.ModelInfo(ctx, name, c.Model)
		if err != nil {
			return err
		}
		if mi.Problem != "" {
			return contract.Refuse(422, "%s", mi.Problem)
		}
		c.ContextTokens, c.MaxOutputTokens = mi.ContextTokens, mi.MaxOutputTokens
	case "remove":
		return s.RemoveModel(ctx, by, name, c.Model, nil)
	case "edit", "enable", "disable":
	default:
		return contract.Refuse(422, "Unknown action.")
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		p, err := r.Providers().Get(ctx, name)
		if err != nil {
			return err
		}
		var have *integrations.Model
		for i := range p.Models {
			if p.Models[i].ID == c.Model {
				have = &p.Models[i]
			}
		}
		if have == nil && c.Action != "add" {
			return contract.Refuse(404, "Provider %s has no model %s.", name, c.Model)
		}
		var what string
		switch c.Action {
		case "add":
			if have != nil {
				return contract.Refuse(422, "Provider %s already offers %s.", name, c.Model)
			}
			err, what = r.Providers().PutModel(ctx, p.ID, integrations.Model{ID: c.Model, ContextTokens: c.ContextTokens, MaxOutputTokens: c.MaxOutputTokens, Vision: c.Vision, Enabled: true}), "added"+limitsWords(c.ContextTokens, c.MaxOutputTokens)
		case "edit", "refresh":
			m := *have
			m.ContextTokens, m.MaxOutputTokens = c.ContextTokens, c.MaxOutputTokens
			what = "set" + limitsWords(c.ContextTokens, c.MaxOutputTokens)
			if c.Action == "refresh" { // a value the provider did not give stays as it is
				m.ContextTokens, m.MaxOutputTokens = cmpOr(c.ContextTokens, have.ContextTokens), cmpOr(c.MaxOutputTokens, have.MaxOutputTokens)
				what = "refreshed from the provider" + limitsWords(c.ContextTokens, c.MaxOutputTokens)
			}
			err = r.Providers().PutModel(ctx, p.ID, m)
		case "enable", "disable":
			m := *have
			m.Enabled, what = c.Action == "enable", c.Action+"d"
			err = r.Providers().PutModel(ctx, p.ID, m)
		}
		if err != nil {
			return err
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "model." + c.Action, Link: "/integrations/providers/" + name + "/models",
			Summary: fmt.Sprintf("provider %s: model %s %s", name, c.Model, what)})
	})
}

// planModel is the removal of one model: the agents whose current version is on it and the runs that are going on it.
func (s *Providers) planModel(provider, model string) planOf {
	return func(ctx context.Context, r integrations.Repos) (integrations.Removal, target, error) {
		p, err := r.Providers().Get(ctx, provider)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		if !slices.ContainsFunc(p.Models, func(m integrations.Model) bool { return m.ID == model }) {
			return integrations.Removal{}, target{}, contract.Refuse(404, "Provider %s has no model %s.", provider, model)
		}
		uses, err := r.Providers().UsedBy(ctx, p.ID, model)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		live, err := r.Providers().LiveRuns(ctx, p.ID, model)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		full := provider + "/" + model
		return integrations.Classify(integrations.ObjModel, full, append(uses, live...)), target{kind: integrations.ObjModel, name: full, ids: []int64{p.ID}, skip: full, prov: provider}, nil
	}
}

// ModelRemoval is what the Remove dialog shows for one model of a provider: the agents on it (each moves to the model the owner picks) and the models they may move to.
func (s *Providers) ModelRemoval(ctx context.Context, provider, model string) (Plan, error) {
	return plan(ctx, s.UoW, s.planModel(provider, model))
}

// RemoveModel takes a model away: the agents whose current version is on it get a next version on the replacement (rep[ObjModel] = "<provider>/<model>"), then the model becomes a
// tombstone, so older versions and runs still show it. Refused while a run that is going uses it. Adding the same model again brings it back.
func (s *Providers) RemoveModel(ctx context.Context, by int64, provider, model string, rep integrations.Replacements) error {
	return remove(ctx, s.UoW, agentsOutside(s.Agents), by, rep, s.planModel(provider, model), func(ctx context.Context, r integrations.Repos, rem integrations.Removal) error {
		p, err := r.Providers().Get(ctx, provider)
		if err != nil {
			return err
		}
		if err := r.Providers().RemoveModel(ctx, p.ID, model); err != nil {
			return err
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "model.remove", Link: "/integrations/providers/" + provider + "/models",
			Summary: fmt.Sprintf("provider %s: model %s removed (%s)", provider, model, releasedWords(rem))})
	})
}

func cmpOr(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

func limitsWords(ctxTok, maxOut int) string {
	return fmt.Sprintf(" (context %s, largest answer %s)", tokensOrUnknown(ctxTok), tokensOrUnknown(maxOut))
}

func tokensOrUnknown(n int) string {
	if n == 0 {
		return "not known"
	}
	return fmt.Sprint(n)
}
