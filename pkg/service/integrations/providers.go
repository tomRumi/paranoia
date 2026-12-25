package integrations

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/config"
	"agent_orchestrator/pkg/domain/integrations"
)

// ProviderBroker is what the providers service asks of the broker (pkg/broker ProviderBroker): the installed provider modules, and one verb of a provider's module, run by
// the broker with the provider's key read from the vault for that call (POST /provider/<name>/<verb>). The app never holds the key.
type ProviderBroker interface {
	ProviderModules(ctx context.Context) ([]integrations.ProviderModule, error)
	// ProviderCall answers the module's JSON, already held to the contract (pkg/connector Validate); a refusal is in the broker's words, which never carry the key.
	ProviderCall(ctx context.Context, provider, verb string, in map[string]any) ([]byte, error)
}

// Providers is the service behind Resources → Models (design M3 §4.3). A key goes only to the broker: never into a row, a history entry, an error or a log.
type Providers struct {
	UoW         integrations.UnitOfWork
	Broker      ProviderBroker // nil: no broker on this instance; lists work, every module call and key write is refused in words
	Vault       Vault          // the Credentials service's vault: the key's write
	GlobalMount string         // the vault mount of shared entries (AO_BAO_MOUNT): a key lives at <mount>/providers/<name>
	// NeverHit is the never list's one rule (pkg/ready NeverHit, which launcher.CheckHosts holds every run's list to), wired by cmd/ao: the service may not import pkg/ready.
	// nil: no provider is added and no check widens a provider's hosts (refused in words), since a host the wall would refuse must not pass here.
	NeverHit func(host string, never []string) (entry string, hit bool)
	Now      func() time.Time
	Agents   AgentMover // Remove writes the agents' next versions on the replacement model; nil: an agent on a removed provider refuses the Remove
}

// neverSetting is the never list's setting (pkg/ready NeverHosts reads the same row for every run start).
const neverSetting = "egress_never_hosts"

// neverHit is the first of the hosts the never list refuses, in words that name the module and the host (design M3 §4.5, MUST 4); nil when none is. The list is read as a run
// start reads it: a missing or unreadable row is an error, never an empty list.
func (s *Providers) neverHit(ctx context.Context, r integrations.Repos, module string, hosts []string) error {
	if len(hosts) == 0 {
		return nil
	}
	if s.NeverHit == nil {
		return contract.Refuse(503, "The never list's rule is not wired on this instance, so the hosts of %s cannot be held to it; nothing was changed.", module)
	}
	raw, ok, err := r.Settings().Lookup(ctx, neverSetting)
	if err != nil {
		return err
	}
	var never []string
	if !ok || json.Unmarshal(raw, &never) != nil {
		return contract.Refuse(409, "The never list (setting %s) cannot be read, so the hosts of %s cannot be held to it; nothing was changed. Save it in Settings → Limits.", neverSetting, module)
	}
	for _, h := range hosts {
		if entry, hit := s.NeverHit(h, never); hit {
			return contract.Refuse(422, "%s", integrations.NeverWords(module, h, entry))
		}
	}
	return nil
}

// Refused says why a module cannot be added now (its hosts hit the never list, or the list cannot be read), "" when it can; the page shows it on the module's line.
func (s *Providers) Refused(ctx context.Context, m integrations.ProviderModule) string {
	if m.Err != "" {
		return "The module did not answer its manifest: " + m.Err
	}
	if err := s.neverHit(ctx, s.UoW.Read(), m.Name, m.Manifest.Hosts()); err != nil {
		return err.Error()
	}
	return ""
}

func (s *Providers) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Providers) noBroker() error {
	return contract.Refuse(503, "Model providers cannot be checked or given a key on this instance: no broker is connected.")
}

// Modules is the installed provider modules (the broker's catalog, profile provider), by name.
func (s *Providers) Modules(ctx context.Context) ([]integrations.ProviderModule, error) {
	if s.Broker == nil {
		return nil, s.noBroker()
	}
	ms, err := s.Broker.ProviderModules(ctx)
	if err != nil {
		return nil, err
	}
	ms = slices.Clone(ms) // the broker's slice is not ours to reorder
	slices.SortFunc(ms, func(a, b integrations.ProviderModule) int { return strings.Compare(a.Name, b.Name) })
	return ms, nil
}

// Module is one installed provider module, or a refusal in words.
func (s *Providers) Module(ctx context.Context, name string) (integrations.ProviderModule, error) {
	ms, err := s.Modules(ctx)
	if err != nil {
		return integrations.ProviderModule{}, err
	}
	for _, m := range ms {
		if m.Name == name {
			if m.Err != "" {
				return m, contract.Refuse(409, "The provider module %s is installed, but did not answer its manifest: %s", name, m.Err)
			}
			return m, nil
		}
	}
	return integrations.ProviderModule{}, contract.Refuse(422, "No provider module %q is installed. Modules are installed by the operator (ops/install-connectors.sh); pick one of the list.", name)
}

// List is every provider with its key's version from the vault (never the value), the current harnesses that accept its sign-in kind, and its module's title when the
// broker answers.
func (s *Providers) List(ctx context.Context) ([]integrations.Provider, error) {
	ps, err := s.UoW.Read().Providers().List(ctx)
	if err != nil {
		return nil, err
	}
	return s.complete(ctx, ps)
}

// Get is one provider as List gives it; a missing one is a 404 refusal.
func (s *Providers) Get(ctx context.Context, name string) (integrations.Provider, error) {
	p, err := s.UoW.Read().Providers().Get(ctx, name)
	if err != nil {
		return p, err
	}
	ps, err := s.complete(ctx, []integrations.Provider{p})
	if err != nil {
		return p, err
	}
	return ps[0], nil
}

func (s *Providers) complete(ctx context.Context, ps []integrations.Provider) ([]integrations.Provider, error) {
	var meta map[string]integrations.ValueMeta
	if s.Vault != nil {
		meta, _ = s.Vault.Meta(ctx) // no versions is shown as such; the list still works
	}
	titles := map[string]string{}
	if s.Broker != nil {
		if ms, err := s.Broker.ProviderModules(ctx); err == nil {
			for _, m := range ms {
				titles[m.Name] = m.Manifest.Title
			}
		}
	}
	hs, err := s.UoW.Read().Providers().Harnesses(ctx)
	if err != nil {
		return nil, err
	}
	for i := range ps {
		ps[i].Title = titles[ps[i].Module]
		if ps[i].Key != nil {
			ps[i].Key.Value = meta[ps[i].Key.Name]
		}
		ps[i].Pairs = integrations.PairsWith(hs, ps[i].Auth)
	}
	return ps, nil
}

// UnattendedOAuth is the setting allow_unattended_oauth (pkg/deputy's rule reads it): whether the deputy-owner checks cards on its own on a subscription (OAuth) provider.
// The provider page shows it for an OAuth provider, linked to where it is changed.
func (s *Providers) UnattendedOAuth(ctx context.Context) (bool, error) {
	return config.Get(ctx, s.UoW.Read().Settings(), config.AllowUnattendedOAuth)
}

// AgentsOn is the agents whose current version is on the provider (what a Remove moves), each with its page.
func (s *Providers) AgentsOn(ctx context.Context, name string) ([]integrations.Use, error) {
	p, err := s.UoW.Read().Providers().Get(ctx, name)
	if err != nil {
		return nil, err
	}
	return s.UoW.Read().Providers().UsedBy(ctx, p.ID, "")
}

// Added is the outcome of Add: the provider (kept whatever the check said) and its first check.
type Added struct {
	Provider integrations.Provider
	Check    integrations.Check
}

// Add makes a provider from an installed module (design M3 §4.3): in one unit of work the row, the key's credential (class provider_key at <mount>/providers/<name>, the
// sign-in option's field) and the history row; then the key goes to the vault through the broker, and the module's check runs. A failed check keeps the provider and says why,
// so the owner fixes the key without losing the row. A sign-in option whose check is none is not checked. name "" is the module's default name; key is required unless the sign-in kind is none.
func (s *Providers) Add(ctx context.Context, by int64, module string, auth integrations.AuthKind, name, key string) (Added, error) {
	return s.add(ctx, by, module, auth, name, key, "")
}

// add is Add; proven, when set, is what proved the key already (a sign-in), and is recorded as its check instead of asking the module.
func (s *Providers) add(ctx context.Context, by int64, module string, auth integrations.AuthKind, name, key, proven string) (Added, error) {
	if s.Broker == nil || s.Vault == nil {
		return Added{}, s.noBroker()
	}
	mf, opt, name, err := s.addRequest(ctx, module, auth, name, key)
	if err != nil {
		return Added{}, err
	}
	p := integrations.Provider{Name: name, Module: module, Title: mf.Title, Wire: mf.Wire, BaseURL: mf.DefaultBaseURL, Auth: opt.Kind, Enabled: true, ModuleConfig: map[string]any{}, EgressHosts: mf.Hosts()}
	if p.EgressHosts == nil {
		p.EgressHosts = []string{} // recorded as reaching nothing (a test module), not as a row from before 0728
	}
	if err := s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error { return s.addRows(ctx, r, by, &p, mf, opt) }); err != nil {
		return Added{}, err
	}
	if p.Key != nil {
		if err := s.Vault.Write(ctx, p.Key.Name, key, by); err != nil {
			return Added{Provider: p}, contract.Refuse(refusalCode(err), "Model provider %s was added, but its key was not saved (%s). Set it on the provider's page.", name, strings.TrimSuffix(err.Error(), "."))
		}
	}
	if opt.Check == "none" { // the sign-in option needs no check (the fake provider's none): the module is not asked
		return Added{Provider: p}, nil
	}
	c, err := s.check(ctx, by, name, proven)
	return Added{Provider: p, Check: c}, afterSave(err)
}

// keySaved marks an error that came after the key was written to the vault: the key is saved, only what followed failed.
type keySaved struct{ error }

func (e keySaved) Unwrap() error { return e.error }

func afterSave(err error) error {
	if err == nil {
		return nil
	}
	return keySaved{err}
}

// addRequest holds an Add to the module's manifest: an installed module, one of its sign-in options (default: its default), a usable name (default: the module's), and a key
// exactly when the option takes one. It returns the manifest, the option and the name.
func (s *Providers) addRequest(ctx context.Context, module string, auth integrations.AuthKind, name, key string) (integrations.ProviderManifest, integrations.AuthOption, string, error) {
	var none integrations.AuthOption
	if !integrations.ValidModuleName(module) {
		return integrations.ProviderManifest{}, none, "", contract.Refuse(422, "%q is not a module name.", module)
	}
	mod, err := s.Module(ctx, module)
	if err != nil {
		return integrations.ProviderManifest{}, none, "", err
	}
	mf := mod.Manifest
	if auth == "" {
		auth = mf.DefaultAuth().Kind
	}
	opt, ok := mf.AuthOption(auth)
	if !ok {
		var kinds []string
		for _, o := range mf.Auth {
			kinds = append(kinds, string(o.Kind))
		}
		return mf, none, "", contract.Refuse(422, "The module %s does not sign in with %s; it offers %s.", module, auth, strings.Join(kinds, ", "))
	}
	if name == "" {
		name = integrations.DefaultProviderName(module, mf, auth)
	}
	if err := integrations.ValidateProviderName(name); err != nil {
		return mf, opt, name, err
	}
	switch {
	case auth == integrations.AuthNone && key != "":
		return mf, opt, name, contract.Refuse(422, "The sign-in option %s takes no key; nothing was added.", opt.Label)
	case auth != integrations.AuthNone && strings.TrimSpace(key) == "":
		return mf, opt, name, contract.Refuse(422, "Paste the %s: %s Nothing was added.", strings.ToLower(opt.Label), opt.HowTo)
	case auth != integrations.AuthNone && s.GlobalMount == "":
		return mf, opt, name, contract.Refuse(500, "no vault mount is configured for shared credentials")
	}
	return mf, opt, name, checkValue(key)
}

// addRows is Add's unit of work: the never list's rule first (MUST 4: a host the wall would refuse at every Prepare is refused here, in words, before anything is written),
// then the row, the module's starting models (on: what the agent config editor offers; the Claude module's known models), the key's credential, and the history row.
func (s *Providers) addRows(ctx context.Context, r integrations.Repos, by int64, p *integrations.Provider, mf integrations.ProviderManifest, opt integrations.AuthOption) error {
	if err := s.neverHit(ctx, r, p.Module, p.EgressHosts); err != nil {
		return err
	}
	after, _ := json.Marshal(map[string]any{"name": p.Name, "module": p.Module, "auth": p.Auth, "wire": p.Wire, "base_url": p.BaseURL, "egress_hosts": p.EgressHosts})
	summary := fmt.Sprintf("model provider %s added from module %s (%s), signs in with %s", p.Name, p.Module, mf.Title, opt.Label)
	if len(p.EgressHosts) > 0 {
		summary += "; its runs may reach " + strings.Join(p.EgressHosts, ", ")
	}
	created, err := r.Providers().Create(ctx, *p)
	if err != nil {
		return err
	}
	p.ID = created.ID
	var ids []string
	for _, m := range mf.Models {
		if err := r.Providers().PutModel(ctx, p.ID, integrations.Model{ID: m.ID, ContextTokens: m.ContextTokens, MaxOutputTokens: m.MaxOutputTokens, Vision: m.Vision, Enabled: true}); err != nil {
			return err
		}
		ids = append(ids, m.ID)
	}
	if len(ids) > 0 {
		summary += "; models " + strings.Join(ids, ", ") + " (the module's starting list)"
	}
	if opt.Kind != integrations.AuthNone {
		rows, err := r.Credentials().Declare(ctx, by, []integrations.Credential{integrations.ProviderKey(s.GlobalMount, p.Name, opt.VaultField)})
		if err != nil {
			return err
		}
		p.Key = &rows[0]
		if err := r.Providers().SetKey(ctx, p.ID, p.Key.ID); err != nil {
			return err
		}
		summary += fmt.Sprintf("; its key is credential %s (%s, field %s; the value is not recorded)", p.Key.Name, p.Key.Vault.FullPath(), opt.VaultField)
	}
	return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "provider.added", Summary: summary, Link: "/integrations/providers", After: after})
}

// SetKey writes a new version of the provider's key (also the rotation: the vault keeps the old one; runs already started keep the value they were given), then checks it.
func (s *Providers) SetKey(ctx context.Context, by int64, name, key string) (integrations.Check, error) {
	return s.setKey(ctx, by, name, key, "")
}

func (s *Providers) setKey(ctx context.Context, by int64, name, key, proven string) (integrations.Check, error) {
	if s.Broker == nil || s.Vault == nil {
		return integrations.Check{}, s.noBroker()
	}
	p, err := s.UoW.Read().Providers().Get(ctx, name)
	if err != nil {
		return integrations.Check{}, err
	}
	switch {
	case p.Auth == integrations.AuthNone:
		return integrations.Check{}, contract.Refuse(422, "%s signs in with no key; there is nothing to set.", name)
	case p.Key == nil:
		return integrations.Check{}, contract.Refuse(409, "%s names no key credential; it was added by hand. Add it again from its module to give it a key.", name)
	case strings.TrimSpace(key) == "":
		return integrations.Check{}, contract.Refuse(422, "A key is required; nothing was written.")
	}
	if err := checkValue(key); err != nil {
		return integrations.Check{}, err
	}
	if proven != "" { // the provider may have been added again, with an API key, while the sign-in was open
		if err := signInTakes(p); err != nil {
			return integrations.Check{}, err
		}
	}
	if err := s.Vault.Write(ctx, p.Key.Name, key, by); err != nil {
		return integrations.Check{}, err
	}
	if p.Module == "" {
		return integrations.Check{}, nil
	}
	c, err := s.check(ctx, by, name, proven)
	return c, afterSave(err)
}

// Check runs the module's check of the provider (its key, read by the broker for that call) and keeps the outcome on the row. A provider added by hand has no module to ask.
// It also takes the module's hosts again (an updated module may name others): held to the never list first, so a host on it is the check's failed outcome, in words, and the
// recorded hosts stay as they were (readiness then names the provider for a host that the list took later).
func (s *Providers) Check(ctx context.Context, by int64, name string) (integrations.Check, error) {
	return s.check(ctx, by, name, "")
}

func (s *Providers) check(ctx context.Context, by int64, name, proven string) (integrations.Check, error) {
	if s.Broker == nil {
		return integrations.Check{}, s.noBroker()
	}
	p, err := s.UoW.Read().Providers().Get(ctx, name)
	if err != nil {
		return integrations.Check{}, err
	}
	if p.Module == "" {
		return integrations.Check{}, contract.Refuse(409, "%s was added by hand, before provider modules: no module can check it.", name)
	}
	c := integrations.Check{At: s.now()}
	var hosts []string // the module's hosts now; nil: keep the row's
	if mod, err := s.Module(ctx, p.Module); err == nil {
		if h := mod.Manifest.Hosts(); !slices.Equal(h, p.EgressHosts) {
			hosts = h
			if hosts == nil {
				hosts = []string{}
			}
		}
	}
	if hosts != nil {
		if err := s.neverHit(ctx, s.UoW.Read(), p.Module, hosts); err != nil {
			c = integrations.Failed(integrations.KindProvider, name, integrations.ClassBlocked, err.Error(), c)
			hosts = nil
		}
	}
	switch {
	case c.Text == "" && proven != "":
		c.OK, c.Text = true, proven
	case c.Text == "":
		out, err := s.Broker.ProviderCall(ctx, name, "check", nil)
		if err == nil {
			var a integrations.CheckAnswer
			if err = json.Unmarshal(out, &a); err == nil {
				switch {
				case a.OK && a.Text == "":
					c.OK, c.Text = true, "The provider accepted the key."
				case a.OK:
					c.OK, c.Text = true, a.Text
				default:
					c = integrations.Failed(integrations.KindProvider, name, integrations.ParseClass(a.Class), a.Text, c)
				}
				if a.OK && a.Account != "" {
					c.Text += " (account " + a.Account + ")"
				}
			}
		}
		if err != nil { // the module did not answer: that is the check's outcome too, kept in words
			c = integrations.Failed(integrations.KindProvider, name, integrations.ClassOfCall(err.Error()), err.Error(), c)
		}
	}
	if err := s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		if hosts != nil {
			if err := r.Providers().SetEgress(ctx, p.ID, hosts); err != nil {
				return err
			}
			if err := r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "provider.egress", Link: "/integrations/providers/" + name,
				Summary: fmt.Sprintf("model provider %s: its runs may now reach %s (module %s's hosts, taken at a check; before: %s)", name, words(hosts), p.Module, words(p.Hosts()))}); err != nil {
				return err
			}
		}
		return r.Providers().RecordCheck(ctx, p.ID, c)
	}); err != nil {
		return c, err
	}
	return c, nil
}

func words(hosts []string) string {
	if len(hosts) == 0 {
		return "no host"
	}
	return strings.Join(hosts, ", ")
}

// SetEnabled switches the provider on or off, with a history row.
func (s *Providers) SetEnabled(ctx context.Context, by int64, name string, on bool) error {
	word := map[bool]string{true: "enabled", false: "disabled"}[on]
	return s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		p, err := r.Providers().Get(ctx, name)
		if err != nil {
			return err
		}
		if err := r.Providers().SetEnabled(ctx, p.ID, on); err != nil {
			return err
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "provider." + word, Link: "/integrations/providers", Summary: "model provider " + name + " " + word})
	})
}

// plan is the removal of a provider: the agents whose current version is on it (each moves to the model the owner picks) and the runs that are going on it.
func (s *Providers) plan(name string) planOf {
	return func(ctx context.Context, r integrations.Repos) (integrations.Removal, target, error) {
		p, err := r.Providers().Get(ctx, name)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		uses, err := r.Providers().UsedBy(ctx, p.ID, "")
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		live, err := r.Providers().LiveRuns(ctx, p.ID, "")
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		return integrations.Classify(integrations.ObjProvider, name, append(uses, live...)), target{kind: integrations.ObjProvider, name: name, ids: []int64{p.ID}}, nil
	}
}

// Removal is what the Remove dialog shows for the provider: the agents on it, each with its page, and the models they may move to.
func (s *Providers) Removal(ctx context.Context, name string) (Plan, error) {
	return plan(ctx, s.UoW, s.plan(name))
}

// Remove removes a provider and moves nothing: an agent on it refuses the Remove, in words (the deputy-owner's way; RemoveWith takes the model to move them to).
func (s *Providers) Remove(ctx context.Context, by int64, name string) error {
	return s.RemoveWith(ctx, by, name, nil)
}

// RemoveWith removes a provider: the agents whose current version is on it get a next version on the replacement model (rep[ObjModel], "<provider>/<model>"), then in one unit its
// models, its row, its key's rows (tombstones: older agent versions and runs keep naming them) and a history row are written, and the key's vault entry is destroyed through the
// broker last, so a refused delete keeps everything. A run that is going on it refuses the Remove.
func (s *Providers) RemoveWith(ctx context.Context, by int64, name string, rep integrations.Replacements) error {
	if p, err := s.UoW.Read().Providers().Get(ctx, name); err != nil {
		return err
	} else if p.Key != nil && s.Vault == nil {
		return s.noBroker()
	}
	return remove(ctx, s.UoW, agentsOutside(s.Agents), by, rep, s.plan(name), func(ctx context.Context, r integrations.Repos, rem integrations.Removal) error {
		p, err := r.Providers().Get(ctx, name)
		if err != nil {
			return err
		}
		if p.Key != nil {
			if err := keyHeldElsewhere(ctx, r, *p.Key, integrations.UseProvider, name); err != nil {
				return err
			}
		}
		if err := r.Providers().Remove(ctx, p.ID); err != nil {
			return err
		}
		summary := "model provider " + name + " removed (" + releasedWords(rem) + ")"
		if p.Key != nil {
			if _, err := r.Credentials().RemoveEntry(ctx, p.Key.Vault.FullPath()); err != nil {
				return err
			}
			summary += "; its key " + p.Key.Name + " and its vault entry " + p.Key.Vault.FullPath() + " with every version"
		}
		before, _ := json.Marshal(map[string]any{"name": name, "module": p.Module, "auth": p.Auth})
		if err := r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "provider.removed", Link: "/integrations/providers", Before: before, Summary: summary}); err != nil {
			return err
		}
		if p.Key != nil {
			return s.Vault.Destroy(ctx, p.Key.Name, by)
		}
		return nil
	})
}

// keyHeldElsewhere refuses the removal of an object's own credential (a provider's key, a code host's token) while something other than the object uses it: that is the
// Credentials page's Remove, which names each holder and asks for a replacement.
func keyHeldElsewhere(ctx context.Context, r integrations.Repos, key integrations.Credential, own integrations.UseKind, owner string) error {
	uses, err := r.Credentials().UsedBy(ctx, []integrations.Credential{key})
	if err != nil {
		return err
	}
	var others []integrations.Use
	for _, u := range uses[key.ID] {
		if u.Kind != own || u.Name != owner {
			others = append(others, u)
		}
	}
	if len(others) > 0 {
		rem := integrations.Classify(integrations.ObjCredential, key.Name, others)
		return &integrations.CannotRemove{Removal: rem, Open: rem.Holders}
	}
	return nil
}
