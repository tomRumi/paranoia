package integrations

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// CodeHostBroker is what the code hosts service asks of the broker (pkg/broker CodeHostBroker). The app never holds a token: the broker reads the host's token from the vault
// for each call and hands it to the module only.
type CodeHostBroker interface {
	// CodeHostModules is the installed code-profile connectors that can be registered as a host (they offer host_check and name host_config).
	CodeHostModules(ctx context.Context) ([]integrations.CodeHostModule, error)
	// HostCall is one host verb (host_check, repo_list, repo_create) of the host's module, with the host's address and token (POST /codehost/<name>/<verb>); in is the verb's
	// input (repo_create: {"name": ...}), nil for the others.
	HostCall(ctx context.Context, host, verb string, in map[string]any) ([]byte, error)
	// ProjectCall is one verb of the project's connector as the broker assembles it (POST /connector/<project>/<verb>): for a project on a host, the host's config and token.
	ProjectCall(ctx context.Context, slug, verb string, in map[string]any) ([]byte, error)
	// Webhook makes or keeps the project's repository's hook to the broker's webhook listener, with the webhook secret the broker makes when the vault has none yet
	// (POST /codehost-webhook/<project>). A broker with no listener refuses in words.
	Webhook(ctx context.Context, slug string) ([]byte, error)
}

// CodeHosts is the service behind Resources → Code hosts and the project's pick of a host (design M3 §5.3). A token goes only to the broker.
type CodeHosts struct {
	UoW         integrations.UnitOfWork
	Broker      CodeHostBroker // nil: lists work; every host call and token write is refused in words
	Vault       Vault
	GlobalMount string // a host's token lives at <mount>/codehosts/<name>#token
	Now         func() time.Time
}

func (s *CodeHosts) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *CodeHosts) noBroker() error {
	return contract.Refuse(503, "Code hosts cannot be checked or given a token on this instance: no broker is connected.")
}

// Modules is the installed code host modules, by name.
func (s *CodeHosts) Modules(ctx context.Context) ([]integrations.CodeHostModule, error) {
	if s.Broker == nil {
		return nil, s.noBroker()
	}
	ms, err := s.Broker.CodeHostModules(ctx)
	if err != nil {
		return nil, err
	}
	ms = slices.Clone(ms)
	slices.SortFunc(ms, func(a, b integrations.CodeHostModule) int { return strings.Compare(a.Name, b.Name) })
	return ms, nil
}

func (s *CodeHosts) module(ctx context.Context, name string) (integrations.CodeHostModule, error) {
	ms, err := s.Modules(ctx)
	if err != nil {
		return integrations.CodeHostModule{}, err
	}
	for _, m := range ms {
		if m.Name == name {
			if m.Err != "" {
				return m, contract.Refuse(409, "The code host module %s is installed, but did not answer its manifest: %s", name, m.Err)
			}
			return m, nil
		}
	}
	return integrations.CodeHostModule{}, contract.Refuse(422, "No code host module %q is installed. Modules are installed by the operator (ops/install-connectors.sh); pick one of the list.", name)
}

// withTokenVersions gives each host's token the version the vault holds (never the value): the one place the status of a bot token is read, for the list and for one host
// alike (the card on the list and the host's own page once disagreed: "set, version 1" and "no value yet").
func (s *CodeHosts) withTokenVersions(ctx context.Context, hs ...*integrations.CodeHost) {
	var meta map[string]integrations.ValueMeta
	if s.Vault != nil {
		meta, _ = s.Vault.Meta(ctx) // no versions is shown as such; the list still works
	}
	for _, h := range hs {
		if h.Token != nil {
			h.Token.Value = meta[h.Token.Name]
		}
	}
}

// List is every host, with its token's version from the vault (never the value).
func (s *CodeHosts) List(ctx context.Context) ([]integrations.CodeHost, error) {
	hs, err := s.UoW.Read().CodeHosts().List(ctx)
	if err != nil {
		return nil, err
	}
	ptrs := make([]*integrations.CodeHost, len(hs))
	for i := range hs {
		ptrs[i] = &hs[i]
	}
	s.withTokenVersions(ctx, ptrs...) // one read of the vault's versions for the list
	return hs, nil
}

// Get is one host by name, with its token's version as List gives it.
func (s *CodeHosts) Get(ctx context.Context, name string) (integrations.CodeHost, error) {
	h, err := s.UoW.Read().CodeHosts().Get(ctx, name)
	if err != nil {
		return h, err
	}
	s.withTokenVersions(ctx, &h)
	return h, nil
}

// Registration is what registers a host: the module, the name, the address, the bot token (write-only) or, for the install's bundled Forgejo, a token the install already
// wrote to the host's vault entry (TokenInVault: the value never passes through the app).
type Registration struct {
	Module, Name, URL, Token string
	Bundled, TokenInVault    bool
}

// Registered is the outcome of Register: the host (kept whatever the check said) and its first check.
type Registered struct {
	Host  integrations.CodeHost
	Check integrations.Check
}

// registration holds what Register is given (the name defaulted to the module's), against the installed module, and returns the host it would register.
func (s *CodeHosts) registration(ctx context.Context, in *Registration) (integrations.CodeHost, error) {
	if s.Broker == nil || s.Vault == nil {
		return integrations.CodeHost{}, s.noBroker()
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		in.Name = in.Module
	}
	if err := integrations.ValidateHostName(in.Name); err != nil {
		return integrations.CodeHost{}, err
	}
	if !integrations.ValidModuleName(in.Module) {
		return integrations.CodeHost{}, contract.Refuse(422, "%q is not a module name.", in.Module)
	}
	switch {
	case in.TokenInVault && in.Token != "":
		return integrations.CodeHost{}, contract.Refuse(422, "A token already in the vault is not typed again.")
	case !in.TokenInVault && strings.TrimSpace(in.Token) == "":
		return integrations.CodeHost{}, contract.Refuse(422, "Paste the bot account's token. Nothing was registered.")
	}
	if err := checkValue(in.Token); err != nil {
		return integrations.CodeHost{}, err
	}
	mod, err := s.module(ctx, in.Module)
	if err != nil {
		return integrations.CodeHost{}, err
	}
	if !mod.Offers("host_check") {
		return integrations.CodeHost{}, contract.Refuse(422, "The module %s cannot be registered as a code host: it offers no host_check.", in.Module)
	}
	if strings.TrimSpace(in.URL) == "" { // the kind's public instance, when its module names one
		in.URL = mod.HostConfig.DefaultWebURL
	}
	addr, err := integrations.HostURL(in.URL)
	if err != nil {
		return integrations.CodeHost{}, err
	}
	if s.GlobalMount == "" {
		return integrations.CodeHost{}, contract.Refuse(500, "no vault mount is configured for shared credentials")
	}
	return integrations.CodeHost{Name: in.Name, Module: in.Module, WebURL: addr, APIURL: mod.HostConfig.APIURLFor(addr), Bundled: in.Bundled, HostConfig: mod.HostConfig}, nil
}

// Register adds a code host (design M3 §5.3): in one unit of work the row, the token's credential (tool, connector only, shared) and the history row; then the token goes to
// the vault through the broker and the module's host_check runs. A failed check keeps the host and says why. A host of that name that exists with no token (the migration's
// forgejo row) gets the token instead, so the install's registration can run again.
func (s *CodeHosts) Register(ctx context.Context, by int64, in Registration) (Registered, error) {
	h, err := s.registration(ctx, &in)
	if err != nil {
		return Registered{}, err
	}
	addr := h.WebURL
	existing, gerr := s.UoW.Read().CodeHosts().Get(ctx, in.Name)
	switch {
	case gerr == nil && existing.Token != nil && in.TokenInVault: // the install, run again: kept
		return Registered{Host: existing}, nil
	case gerr == nil && existing.Token != nil:
		return Registered{}, contract.Refuse(422, "A code host named %s is already registered; set a new token on its card, or pick another name.", in.Name)
	case gerr == nil && (existing.Module != in.Module || existing.WebURL != addr):
		return Registered{}, contract.Refuse(422, "A code host named %s is already registered with module %s at %s; pick another name.", in.Name, existing.Module, existing.WebURL)
	case gerr != nil && Code(gerr) != 404:
		return Registered{}, gerr
	}
	after, _ := json.Marshal(map[string]any{"name": h.Name, "module": h.Module, "url": addr, "api_url": h.APIURL, "bundled": h.Bundled})
	tok := integrations.CodeHostToken(s.GlobalMount, h.Name)
	err = s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		if gerr == nil {
			h = existing
		} else {
			var err error
			if h, err = r.CodeHosts().Register(ctx, by, h); err != nil {
				return err
			}
		}
		rows, err := r.Credentials().Declare(ctx, by, []integrations.Credential{tok})
		if err != nil {
			return err
		}
		tok = rows[0]
		if err := r.CodeHosts().SetToken(ctx, h.ID, tok.ID); err != nil {
			return err
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "codehost.registered", Link: "/integrations/code-hosts", After: after,
			Summary: fmt.Sprintf("code host %s registered (module %s, %s%s); its bot token is credential %s (%s; the value is not recorded)", h.Name, h.Module, addr,
				map[bool]string{true: ", the Forgejo of this box", false: ""}[h.Bundled], tok.Name, tok.Vault.FullPath())})
	})
	if err != nil {
		return Registered{}, err
	}
	h.Token = &tok
	if !in.TokenInVault {
		if err := s.Vault.Write(ctx, tok.Name, in.Token, by); err != nil {
			return Registered{Host: h}, contract.Refuse(refusalCode(err), "Code host %s was registered, but its token was not saved (%s). Set it on the host's card.", h.Name, strings.TrimSuffix(err.Error(), "."))
		}
	}
	c, err := s.Check(ctx, h.Name)
	return Registered{Host: h, Check: c}, err
}

// SetToken writes a new version of the host's bot token (also the rotation: the vault keeps the old one), declaring the token's credential when the host has none yet (the
// migration's forgejo row), then checks it.
func (s *CodeHosts) SetToken(ctx context.Context, by int64, name, token string) (integrations.Check, error) {
	if s.Broker == nil || s.Vault == nil {
		return integrations.Check{}, s.noBroker()
	}
	if strings.TrimSpace(token) == "" {
		return integrations.Check{}, contract.Refuse(422, "A token is required; nothing was written.")
	}
	if err := checkValue(token); err != nil {
		return integrations.Check{}, err
	}
	h, err := s.UoW.Read().CodeHosts().Get(ctx, name)
	if err != nil {
		return integrations.Check{}, err
	}
	tok := h.Token
	if tok == nil {
		if s.GlobalMount == "" {
			return integrations.Check{}, contract.Refuse(500, "no vault mount is configured for shared credentials")
		}
		row := integrations.CodeHostToken(s.GlobalMount, name)
		if err := s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
			rows, err := r.Credentials().Declare(ctx, by, []integrations.Credential{row})
			if err != nil {
				return err
			}
			row = rows[0]
			if err := r.CodeHosts().SetToken(ctx, h.ID, row.ID); err != nil {
				return err
			}
			return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "codehost.token", Link: "/integrations/code-hosts",
				Summary: fmt.Sprintf("code host %s: its bot token is now credential %s (%s; the value is not recorded)", name, row.Name, row.Vault.FullPath())})
		}); err != nil {
			return integrations.Check{}, err
		}
		tok = &row
	}
	if err := s.Vault.Write(ctx, tok.Name, token, by); err != nil {
		return integrations.Check{}, err
	}
	return s.Check(ctx, name)
}

// Check runs the module's host_check with the host's token (read by the broker for that call) and keeps the outcome, the bot and the scopes on the row, with the module's host_config as installed now (the stored one stays, said in the check text, when the module is not installed or does not answer).
func (s *CodeHosts) Check(ctx context.Context, name string) (integrations.Check, error) {
	if s.Broker == nil {
		return integrations.Check{}, s.noBroker()
	}
	h, err := s.UoW.Read().CodeHosts().Get(ctx, name)
	if err != nil {
		return integrations.Check{}, err
	}
	if h.Token == nil {
		return integrations.Check{}, contract.Refuse(409, "Code host %s has no bot token yet: set one on its card first.", name)
	}
	c := integrations.Check{At: s.now()}
	var a integrations.HostCheckAnswer
	out, err := s.Broker.HostCall(ctx, name, "host_check", nil)
	if err == nil {
		err = json.Unmarshal(out, &a)
	}
	switch {
	case err != nil:
		c = integrations.Failed(integrations.KindCodeHost, name, integrations.ClassOfCall(err.Error()), err.Error(), c) // internal only when the helper itself failed
	case a.OK && a.Text == "":
		c.OK, c.Text = true, "The host accepted the token."
	case a.OK:
		c.OK, c.Text = true, a.Text
	default:
		raw := a.Text
		if raw == "" {
			raw = strings.Join(a.Problems, "; ")
		}
		c = integrations.Failed(integrations.KindCodeHost, name, integrations.ParseClass(a.Class), raw, c)
	}
	c.Lacks = a.Lacks
	hc := h.HostConfig
	if m, err := s.module(ctx, h.Module); err != nil {
		if note := " (The host's settings are as registered: " + err.Error() + ")"; c.OK {
			c.Text += note
		} else {
			c.Detail += note
		}
	} else {
		hc = m.HostConfig
	}
	if err := s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		return r.CodeHosts().RecordCheck(ctx, h.ID, c, a.BotLogin, a.Scopes, hc)
	}); err != nil {
		return c, err
	}
	return c, nil
}

// Repos is the repositories the host's bot may push to (the module's repo_list); a module without repo_list answers none, and the page lets the owner type one.
func (s *CodeHosts) Repos(ctx context.Context, name string) (integrations.RepoListAnswer, error) {
	var a integrations.RepoListAnswer
	if s.Broker == nil {
		return a, s.noBroker()
	}
	h, err := s.UoW.Read().CodeHosts().Get(ctx, name)
	if err != nil {
		return a, err
	}
	if h.Token == nil {
		return a, contract.Refuse(409, "Code host %s has no bot token yet: set one on its card first.", name)
	}
	out, err := s.Broker.HostCall(ctx, name, "repo_list", nil)
	if err != nil {
		return a, contract.Refuse(502, "Code host %s did not list its repositories: %s", name, strings.TrimSuffix(err.Error(), "."))
	}
	return a, json.Unmarshal(out, &a)
}

// plan is the removal of a host: the projects assigned to it (each goes back to its connector configured by hand), anything else that names its token (not releasable).
func (s *CodeHosts) plan(name string) planOf {
	return func(ctx context.Context, r integrations.Repos) (integrations.Removal, target, error) {
		h, err := r.CodeHosts().Get(ctx, name)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		uses := slices.Clone(h.Projects)
		if h.Token != nil { // a connector configured by hand may name the host's token: that holds it too (a project on the host names it as well, but moves with its pick)
			tu, err := r.Credentials().UsedBy(ctx, []integrations.Credential{*h.Token})
			if err != nil {
				return integrations.Removal{}, target{}, err
			}
			for _, u := range tu[h.Token.ID] {
				onHost := u.Kind == integrations.UseConnector && slices.ContainsFunc(h.Projects, func(p integrations.Use) bool { return p.Name == u.Name })
				if u.Kind != integrations.UseCodeHost && !onHost {
					uses = append(uses, u)
				}
			}
		}
		return integrations.Classify(integrations.ObjCodeHost, name, uses), target{kind: integrations.ObjCodeHost, name: name, ids: []int64{h.ID}}, nil
	}
}

// moveProjects puts a project on the host being removed on the host picked, on the same repository and base branch, through the same pick the project's page makes (the repository's
// health and webhook are made there; a pick that fails stops the Remove with the pick's words). It is a unit of its own, so it runs before the Remove's.
func (s *CodeHosts) moveProjects(ctx context.Context, by int64, tgt target, h integrations.Holder, res resolved) (bool, error) {
	if h.Kind != integrations.UseCodeHost {
		return false, nil
	}
	pc, err := s.UoW.Read().CodeHosts().Project(ctx, h.Name)
	if err != nil {
		return false, err
	}
	base, _ := pc.Config["base"].(string)
	_, err = s.PickForProject(ctx, by, h.Name, res.host, pc.Repo, base)
	return err == nil, err
}

// Removal is what the Remove dialog shows for the host: the projects on it and anything else that names its token, each with its page.
func (s *CodeHosts) Removal(ctx context.Context, name string) (Plan, error) {
	return plan(ctx, s.UoW, s.plan(name))
}

// Remove releases the projects on the host and removes it. See RemoveWith.
func (s *CodeHosts) Remove(ctx context.Context, by int64, name string) error {
	return s.RemoveWith(ctx, by, name, nil)
}

// RemoveWith removes a host: each project assigned to it moves to the host picked (rep[ObjCodeHost]), on the same repository, then in
// one unit the host's row (a tombstone), its token's rows and a history row are written, and the token's vault entry is destroyed through the broker last, so a refused delete
// keeps everything. The webhook secret is the broker's own (managed) and stays.
func (s *CodeHosts) RemoveWith(ctx context.Context, by int64, name string, rep integrations.Replacements) error {
	if h, err := s.UoW.Read().CodeHosts().Get(ctx, name); err != nil {
		return err
	} else if h.Token != nil && s.Vault == nil {
		return s.noBroker()
	}
	return remove(ctx, s.UoW, s.moveProjects, by, rep, s.plan(name), func(ctx context.Context, r integrations.Repos, rem integrations.Removal) error {
		h, err := r.CodeHosts().Get(ctx, name)
		if err != nil {
			return err
		}
		if err := r.CodeHosts().Remove(ctx, h.ID); err != nil {
			return err
		}
		summary := "code host " + name + " removed (" + releasedWords(rem) + ")"
		if h.Token != nil {
			if _, err := r.Credentials().RemoveEntry(ctx, h.Token.Vault.FullPath()); err != nil {
				return err
			}
			summary += "; its bot token " + h.Token.Name + " and its vault entry " + h.Token.Vault.FullPath() + " with every version"
		}
		before, _ := json.Marshal(map[string]any{"name": name, "module": h.Module, "url": h.APIURL})
		if err := r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "codehost.removed", Link: "/integrations/code-hosts", Before: before, Summary: summary}); err != nil {
			return err
		}
		if h.Token != nil {
			return s.Vault.Destroy(ctx, h.Token.Name, by)
		}
		return nil
	})
}
