package integrations

// A project's pick of a code host (design M3 §5.3): its code-host state, the pick with its health and webhook, the move from a hand-made config, and back.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// ProjectCode is a project's connector as the Settings page shows it: on a host (Host set), or configured by hand; for a hand-made config of a host's module, the registered
// host it matches (Match: same module, same address), which "Use code host <name> instead" moves it to.
type ProjectCode struct {
	integrations.ProjectCode
	Host                      *integrations.CodeHost
	Match                     *integrations.CodeHost
	HandURL, HandRepo, HandTk string
}

// Project is the project's code-host state.
func (s *CodeHosts) Project(ctx context.Context, slug string) (ProjectCode, error) {
	pc, err := s.UoW.Read().CodeHosts().Project(ctx, slug)
	if err != nil {
		return ProjectCode{}, err
	}
	out := ProjectCode{ProjectCode: pc}
	if pc.Host != "" {
		h, err := s.UoW.Read().CodeHosts().Get(ctx, pc.Host)
		if err != nil {
			return out, err
		}
		out.Host = &h
		return out, nil
	}
	if pc.Connector == "" {
		return out, nil
	}
	hs, err := s.UoW.Read().CodeHosts().List(ctx)
	if err != nil {
		return out, err
	}
	for i := range hs {
		if hs[i].Module != pc.Connector {
			continue
		}
		u, repo, tk := pc.HandRepo(hs[i].HostConfig)
		if strings.TrimRight(u, "/") == hs[i].APIURL {
			out.Match, out.HandURL, out.HandRepo, out.HandTk = &hs[i], u, repo, tk
			break
		}
	}
	return out, nil
}

// Picked is the outcome of PickForProject: the pick is saved whatever the health and the webhook say, and both are said in words.
type Picked struct {
	Repo        string // the repository the project is on now
	Made        bool   // the bot made it for this pick (CreateRepoForProject)
	HealthOK    bool
	Health      string
	Webhook     bool
	WebhookText string
}

// PickForProject makes the project's connector the host's, with the repository and base branch (design M3 §5.3). In one unit of work: the pick (projects.code_host_id, repo,
// the host's module as the connector, and the config the row keeps for a rollback: KeptForRollback) and the history row. Then the connector's health runs for the project, and
// the repository's webhook is made or kept (with the broker's webhook secret, declared here when no row names it); a refused webhook leaves the project poll-only, said so.
//
// A repository the bot cannot push to is refused (nothing saved) where the module lists the repositories the bot may push to (repo_list): it is not there, or the bot has no
// write access, and the words offer Create where the module can make one. Before, the page said "Saved" and the health below it was red.
func (s *CodeHosts) PickForProject(ctx context.Context, by int64, slug, host, repo, base string) (Picked, error) {
	return s.pick(ctx, by, slug, host, repo, base, true)
}

// mayPush refuses a repository that the module's repo_list does not name. A module without repo_list decides nothing here: the health after the pick says what is wrong, as it always
// did. A module or a list that cannot be read refuses too (503, nothing saved): a check that cannot run must not read as a check that passed.
func (s *CodeHosts) mayPush(ctx context.Context, h integrations.CodeHost, repo string) error {
	m, err := s.module(ctx, h.Module)
	if err != nil {
		return err
	}
	if !m.Offers("repo_list") {
		return nil
	}
	a, err := s.Repos(ctx, h.Name)
	if err != nil {
		return contract.Refuse(503, "Whether the bot of code host %s can push to %s could not be checked (%s). Nothing was saved; try again.", h.Name, repo, strings.TrimSuffix(err.Error(), "."))
	}
	for _, r := range a.Repos {
		if strings.EqualFold(r.Repo, repo) {
			return nil
		}
	}
	way := "Pick one of the bot's repositories, or give the bot write access to it (the repository's settings, collaborators)."
	if m.Offers("repo_create") {
		way = "Pick one of the bot's repositories, or use Create a repository on this page to make it."
	}
	return contract.Refuse(422, "The bot of code host %s cannot push to %s: it is not there, or the bot has no write access to it. Nothing was saved. %s", h.Name, repo, way)
}

// CreateRepoForProject is the owner's path to a repository on a fresh install: the bot makes it on the host through the module's repo_create (private, with its base branch),
// a history row names it, and it is picked for the project as if chosen (PickForProject's saving, health and webhook). A host whose module cannot make one, a name the host
// refuses and a token that may not write are refused in words with nothing saved.
func (s *CodeHosts) CreateRepoForProject(ctx context.Context, by int64, slug, host, name string) (Picked, error) {
	if s.Broker == nil {
		return Picked{}, s.noBroker()
	}
	name = strings.TrimSpace(name)
	if err := integrations.ValidateRepoName(name); err != nil {
		return Picked{}, err
	}
	h, err := s.UoW.Read().CodeHosts().Get(ctx, host)
	if err != nil {
		return Picked{}, err
	}
	if h.Token == nil {
		return Picked{}, contract.Refuse(409, "Code host %s has no bot token yet: set one on its card (Integrations, Code hosts) before a project uses it.", host)
	}
	m, err := s.module(ctx, h.Module)
	if err != nil {
		return Picked{}, err
	}
	if !m.Offers("repo_create") {
		return Picked{}, contract.Refuse(409, "Code host %s (%s) cannot make repositories from here. Make one on the host and pick it from the list, or give the bot write access to an existing one.", host, h.Module)
	}
	if _, err := s.UoW.Read().CodeHosts().Project(ctx, slug); err != nil { // a bad project is refused before the host makes anything it would leave behind
		return Picked{}, err
	}
	raw, err := s.Broker.HostCall(ctx, host, "repo_create", map[string]any{"name": name})
	if err != nil {
		return Picked{}, contract.Refuse(502, "Code host %s did not make the repository %s: %s. Nothing was saved. Check the host (Integrations, Code hosts) and try again.", host, name, strings.TrimSuffix(err.Error(), "."))
	}
	var a integrations.RepoCreateAnswer
	if err := json.Unmarshal(raw, &a); err != nil {
		return Picked{}, contract.Refuse(502, "Code host %s answered the creation of %s in words that do not read: %s. Nothing was saved.", host, name, err.Error())
	}
	if !a.OK {
		return Picked{}, contract.Refuse(422, "Code host %s did not make the repository %s: %s. Nothing was saved.", host, name, strings.TrimSuffix(a.Detail, "."))
	}
	if err := s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		pc, err := r.CodeHosts().Project(ctx, slug)
		if err != nil {
			return err
		}
		pid := pc.Project.ProjectID
		after, _ := json.Marshal(map[string]any{"code_host": host, "repo": a.Repo, "default_branch": a.DefaultBranch})
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "codehost.repo_created", ProjectID: &pid, Link: "/projects/" + slug + "/settings", After: after,
			Summary: fmt.Sprintf("the bot of code host %s made the repository %s for %s (private, base branch %s)", host, a.Repo, slug, orNone(a.DefaultBranch))})
	}); err != nil {
		return Picked{}, contract.Refuse(500, "The repository %s was made on %s, but its record was not kept (%s). Pick it from the list on this page.", a.Repo, host, err.Error())
	}
	p, err := s.pick(ctx, by, slug, host, a.Repo, a.DefaultBranch, false)
	p.Made = true
	if err != nil {
		return p, contract.Refuse(Code(err), "The repository %s was made on %s, but picking it failed: %s Pick it from the list on this page.", a.Repo, host, err.Error())
	}
	return p, nil
}

// pick is PickForProject; verify false skips the repo_list check (the repository was just made by the bot).
func (s *CodeHosts) pick(ctx context.Context, by int64, slug, host, repo, base string, verify bool) (Picked, error) {
	if s.Broker == nil {
		return Picked{}, s.noBroker()
	}
	repo, base = strings.TrimSpace(repo), strings.TrimSpace(base)
	if err := integrations.ValidateRepo(repo); err != nil {
		return Picked{}, err
	}
	if err := integrations.ValidateBranch(base); err != nil {
		return Picked{}, err
	}
	h, err := s.UoW.Read().CodeHosts().Get(ctx, host)
	if err != nil {
		return Picked{}, err
	}
	if h.Token == nil {
		return Picked{}, contract.Refuse(409, "Code host %s has no bot token yet: set one on its card (Integrations, Code hosts) before a project uses it.", host)
	}
	if verify {
		if err := s.mayPush(ctx, h, repo); err != nil {
			return Picked{}, err
		}
	}
	if err := s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		pc, err := r.CodeHosts().Project(ctx, slug)
		if err != nil {
			return err
		}
		cfg := integrations.KeptForRollback(h, repo, base, pc.Config)
		if err := r.CodeHosts().AssignToProject(ctx, slug, h.ID, repo, cfg); err != nil {
			return err
		}
		before, _ := json.Marshal(map[string]any{"connector": pc.Connector, "code_host": pc.Host, "repo": pc.Repo, "config": pc.Config})
		after, _ := json.Marshal(map[string]any{"connector": h.Module, "code_host": h.Name, "repo": repo, "config": cfg})
		was := "configured by hand: " + orNone(pc.Connector)
		if pc.Host != "" {
			was = "code host " + pc.Host + ", " + pc.Repo
		}
		pid := pc.Project.ProjectID
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "project.code_host", ProjectID: &pid, Link: "/projects/" + slug + "/settings",
			Before: before, After: after, Summary: fmt.Sprintf("the connector of %s is now code host %s, repository %s%s (was %s)", slug, h.Name, repo, map[bool]string{true: ", base " + base, false: ""}[base != ""], was)})
	}); err != nil {
		return Picked{}, err
	}
	out := Picked{Repo: repo}
	if raw, err := s.Broker.ProjectCall(ctx, slug, "health", nil); err != nil {
		out.Health = "The connector's health did not run: " + err.Error()
	} else {
		var hl struct {
			OK       bool              `json:"ok"`
			Problems []string          `json:"problems"`
			Points   map[string]string `json:"points"`
		}
		if err := json.Unmarshal(raw, &hl); err != nil {
			hl.Problems = []string{"The connector's health answer does not read: " + err.Error()}
		}
		out.HealthOK = hl.OK
		var bad []string
		for k, v := range hl.Points {
			if v != "ok" {
				bad = append(bad, k)
			}
		}
		slices.Sort(bad)
		switch {
		case hl.OK:
			out.Health = fmt.Sprintf("The bot can read and push to %s, and its base branch exists.", repo)
		case len(hl.Problems) > 0:
			out.Health = strings.Join(hl.Problems, "; ")
		default:
			out.Health = fmt.Sprintf("%s on %s is not usable by the bot: %s not ok.", repo, host, strings.Join(bad, ", "))
		}
	}
	out.Webhook, out.WebhookText, err = s.webhook(ctx, h, slug)
	if err != nil {
		return out, contract.Refuse(500, "The pick of %s is saved, but the webhook's outcome was not kept (%s): %s", slug, err.Error(), out.WebhookText)
	}
	return out, nil
}

// webhook makes or keeps the project's webhook and keeps the outcome on the project: a module without the verb, a broker without a listener, a bot without admin rights on the
// repository each leave the project poll-only, with the reason. The webhook secret's credential row is declared only once the broker has the secret: its call makes the secret
// before it asks the module, so an answer from the module (made, kept or refused) means the vault entry exists; a refusal before that (no listener) declares nothing.
func (s *CodeHosts) webhook(ctx context.Context, h integrations.CodeHost, slug string) (bool, string, error) {
	const poll = " CI results are noticed on the engine's next look."
	ok, text := false, ""
	mods, _ := s.Broker.CodeHostModules(ctx)
	offers := false
	for _, m := range mods {
		if m.Name == h.Module && m.Offers("webhook") {
			offers = true
		}
	}
	switch {
	case !offers:
		text = "The module " + h.Module + " makes no webhook:" + poll
	case s.GlobalMount == "":
		text = "No vault mount is configured, so no webhook secret can be named:" + poll
	default:
		raw, err := s.Broker.Webhook(ctx, slug)
		var a integrations.WebhookAnswer
		if err == nil {
			if err = json.Unmarshal(raw, &a); err != nil {
				err = fmt.Errorf("the module's answer does not read: %v", err)
			}
		}
		if err == nil { // the broker had the secret: name its row
			err = s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
				_, err := r.CodeHosts().SetWebhookSecret(ctx, h.ID, s.GlobalMount)
				return err
			})
		}
		switch {
		case err != nil:
			text = "No webhook: " + strings.TrimSuffix(err.Error(), ".") + "." + poll
		case !a.OK:
			text = "No webhook: " + strings.TrimSuffix(a.Detail, ".") + "." + poll
		default:
			ok, text = true, "Webhook: "+integrations.KindOf(mods, h)+" calls Paranoia when CI ends ("+strings.TrimSuffix(a.Detail, ".")+")."
		}
	}
	err := s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		return r.CodeHosts().RecordWebhook(ctx, slug, ok, text)
	})
	return ok, text, err
}

// UseHostInstead moves a project whose connector is configured by hand for a registered host's module and address onto that host, with the same repository and base: the
// "Use code host <name> instead" action. The hand-made config stays in the row (for a rollback); only the effective config changes.
func (s *CodeHosts) UseHostInstead(ctx context.Context, by int64, slug string) (Picked, error) {
	pc, err := s.Project(ctx, slug)
	if err != nil {
		return Picked{}, err
	}
	if pc.Host != nil {
		return Picked{}, contract.Refuse(409, "%s already uses code host %s.", slug, pc.Host.Name)
	}
	if pc.Match == nil || pc.HandRepo == "" {
		return Picked{}, contract.Refuse(409, "The connector of %s names no repository on a registered code host; pick a host and a repository instead.", slug)
	}
	base, _ := pc.Config["base"].(string)
	return s.PickForProject(ctx, by, slug, pc.Match.Name, pc.HandRepo, base)
}

// ConfigureByHand takes the project off its host: the connector and its kept config stay, and the broker reads them again (design M3 §5.2: "move them back").
func (s *CodeHosts) ConfigureByHand(ctx context.Context, by int64, slug string) error {
	return s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		pc, err := r.CodeHosts().Project(ctx, slug)
		if err != nil {
			return err
		}
		if pc.Host == "" {
			return contract.Refuse(409, "%s is not on a code host; its connector is already configured by hand.", slug)
		}
		if err := r.CodeHosts().Unassign(ctx, slug); err != nil {
			return err
		}
		pid := pc.Project.ProjectID
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "project.code_host", ProjectID: &pid, Link: "/projects/" + slug + "/settings",
			Summary: fmt.Sprintf("the connector of %s is configured by hand again (connector %s, its kept config); it was code host %s, %s", slug, pc.Connector, pc.Host, pc.Repo)})
	})
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
