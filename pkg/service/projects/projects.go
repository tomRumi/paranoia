// Package projects is the service behind a project's Settings (design v3 M5): goals, limits, evidence, the connector and its config. Every rule a save is held to lives here, so the
// page and any other caller (the deputy-owner) get the same checks (the fence on a connector's config, the secrets of this project only, the binding check before the project
// runs), the same history rows and the same refusals. It imports the domain only: the store is behind domain/projects.UnitOfWork, the broker behind domain/projects.Connectors.
package projects

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/projects"
	"agent_orchestrator/pkg/proof/kinds"
)

// Service reads and saves a project's settings.
type Service struct {
	UoW        projects.UnitOfWork
	Connectors projects.Connectors
}

const versionsShown = 20

// Page is a project's settings and the saved versions of its goals, for its Settings page.
func (s *Service) Page(ctx context.Context, slug string) (projects.Project, []projects.VersionRow, error) {
	r := s.UoW.Read().Projects()
	p, err := r.Get(ctx, slug, false)
	if err != nil {
		return p, nil, err
	}
	vs, err := r.GoalsVersions(ctx, p.ID, versionsShown)
	return p, vs, err
}

// Installed lists the connectors installed on the broker that a project may pick (a model provider module serves no project). projects.ErrNoBroker when there is no broker.
func (s *Service) Installed(ctx context.Context) ([]integrations.InstalledConnector, error) {
	if s.Connectors == nil {
		return nil, projects.ErrNoBroker
	}
	all, err := s.Connectors.Installed(ctx)
	return all, err
}

// installed is the connector named pick as the broker reports it, or a refusal in words: only the installed ones can be picked.
func (s *Service) installed(ctx context.Context, pick string) (integrations.InstalledConnector, error) {
	all, err := s.Installed(ctx)
	if errors.Is(err, projects.ErrNoBroker) {
		return integrations.InstalledConnector{}, contract.Refuse(409, "This instance has no broker, so the installed connectors cannot be listed and none can be picked.")
	}
	if err != nil {
		return integrations.InstalledConnector{}, contract.Refuse(503, "The broker did not list the installed connectors: %v", err)
	}
	for _, o := range all {
		if o.Name == pick {
			if o.Provider {
				return integrations.InstalledConnector{}, contract.Refuse(422, "%s is a model provider module, not a project's connector: add it on the model providers page.", pick)
			}
			if o.Err != "" {
				return o, contract.Refuse(409, "The connector %q is installed, but did not answer its manifest: %s", pick, o.Err)
			}
			return o, nil
		}
	}
	return integrations.InstalledConnector{}, contract.Refuse(422, "No connector %q is installed. Connectors are installed by the operator; pick one from the list or none.", pick)
}

// plan is what a save asks of the broker, decided before any row is locked.
type plan struct {
	want                 *string // the connector picked; nil: none
	connChanged, cfgEdit bool
	entry                integrations.InstalledConnector
	entryErr             error
	bind                 bool // the project is checked against its workflow before it is saved as running
	offer                projects.Offer
	before               projects.Project
}

// SaveSettings saves the Settings form of the project slug, written by `by`; from names where the save comes from, for the history row when it turns the project on ("its settings").
// The connector section is saved only when the form carried it. The broker is asked only for what changed (another connector, or an edited config field), and the binding check runs
// only when the project goes from stopped to running, gets another connector or has no goals: a running project's other saves do not depend on the broker.
func (s *Service) SaveSettings(ctx context.Context, by contract.ActorID, slug string, in projects.Settings, from string) error {
	if by <= 0 {
		return contract.Refuse(400, "a change needs the actor who made it")
	}
	if strings.TrimSpace(from) == "" {
		return contract.Refuse(400, "a save needs to say where it comes from")
	}
	goals := strings.TrimSpace(in.Goals)
	rr, rrOK := projects.ParseRounds(in.ReviewRounds)
	if in.MaxAgents < 1 || !rrOK || in.WIPLimit < 1 {
		return contract.Refuse(422, "Max agents and the WIP limit are each at least 1; review rounds is at least 1, or empty for no limit.")
	}
	var shared *string
	if in.SharedPlaces != nil {
		list, err := sharedList(*in.SharedPlaces)
		if err != nil {
			return err
		}
		shared = &list
	}
	pl, err := s.plan(ctx, slug, in, goals)
	if err != nil {
		return err
	}
	return s.UoW.Do(ctx, func(ctx context.Context, r projects.Repos) error {
		p, err := r.Projects().Get(ctx, slug, true)
		if err != nil {
			return err
		}
		if !projects.SameConn(p.Connector, pl.before.Connector) || string(p.Config) != string(pl.before.Config) {
			return contract.Refuse(409, "The connector of this project was changed while you were editing. Reload the page and save again.")
		}
		old := p
		if (pl.connChanged || pl.cfgEdit) && p.OnCodeHost { // the page hides the box; a crafted form must not get through it (it wiped the config kept for a rollback)
			return contract.Refuse(409, "The connector of this project is built from its code host, so it cannot be changed here. Change it on the code host, or take the project off the host first.")
		}
		if pl.connChanged || pl.cfgEdit {
			if err := s.setConnector(ctx, r.Projects(), slug, &p, &pl, in); err != nil {
				return err
			}
		}
		ev, err := evidenceFromForm(in.EvidenceKind, in.EvidenceURL, in.EvidencePages)
		if err != nil {
			return err
		}
		p.Goals, p.MaxAgents, p.ReviewRounds, p.WIPLimit, p.Active, p.Evidence = goals, in.MaxAgents, rr, in.WIPLimit, in.Active, ev
		if shared != nil {
			p.SharedPlaces = *shared
		}
		if err := r.Projects().Save(ctx, p, int64(by)); err != nil {
			return err
		}
		if in.Active {
			if _, err := r.Projects().SwitchOn(ctx, p, int64(by), from); err != nil {
				return err
			}
		}
		if err := s.recordConnector(ctx, r, by, old, p); err != nil {
			return err
		}
		if pl.bind { // binding (design 4.2): a project runs only if it can run its workflow; said now, in words
			gaps, err := r.Binding().Gaps(ctx, slug, pl.offer)
			if err != nil {
				return err
			}
			if len(gaps) > 0 { // each with the page that fixes it (journey 4.1), never a node id or the engine's own names
				return projects.Unready{Refusal: contract.Refuse(422, "Not saved: the project cannot be turned on yet. Do this first, then turn it on:"), Fixes: gaps}
			}
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: "project.settings", ProjectID: &p.ID,
			Summary: "saved the settings of " + slug + " (goals " + sha(goals)[:8] + ", evidence " + string(ev) + ")"})
	})
}

// sharedList is the field "Shared lists and documents" as it is kept: one trimmed line each, every line one that contract.Shared can read.
func sharedList(in string) (string, error) {
	var out []string
	for _, l := range strings.Split(in, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if _, err := path.Match(l, ""); err != nil || strings.HasPrefix(l, "/") {
			return "", contract.Refuse(422, "Shared lists and documents: %.80q is not a file, a pattern or a folder of the project (no leading \"/\"; a folder ends in \"/\").", l)
		}
		out = append(out, l)
	}
	list := strings.Join(out, "\n")
	if len(list) > 10000 {
		return "", contract.Refuse(422, "Shared lists and documents: at most 10000 characters.")
	}
	return list, nil
}

// plan reads the project as it is and asks the broker for what the save changes. Nothing is locked.
func (s *Service) plan(ctx context.Context, slug string, in projects.Settings, goals string) (plan, error) {
	var pl plan
	p, err := s.UoW.Read().Projects().Get(ctx, slug, false)
	if err != nil {
		return pl, err
	}
	pl.before = p
	pick := ""
	if in.Connector != nil {
		pick = in.Connector.Name
		if pick != "" {
			pl.want = &pick
		}
		pl.connChanged = !projects.SameConn(p.Connector, pl.want)
		pl.cfgEdit = !pl.connChanged && pl.want != nil && projects.CfgEdited(p.Config, in.Config)
	}
	if pl.want != nil && (pl.connChanged || pl.cfgEdit) {
		pl.entry, pl.entryErr = s.installed(ctx, pick)
	}
	pl.bind = in.Active && (!p.Active || pl.connChanged || goals == "") // an active project saved with no goals is checked too: every run starts from them
	if pl.bind && !pl.connChanged && s.Connectors != nil {
		pl.offer = s.Connectors.Offer(ctx, slug)
	} else if pl.bind && !pl.connChanged {
		pl.offer = projects.Offer{Err: "this build cannot list the installed connectors, so the workflow cannot be checked against the project's connector"}
	}
	return pl, nil
}

// setConnector puts the picked connector and its config on p: another connector starts with an empty config (its own defaults apply; what the page posted belongs to the old one and
// is not read), the same one has the posted fields applied to its stored config, held to the fence and to this project's secrets.
func (s *Service) setConnector(ctx context.Context, r projects.ProjectRepo, slug string, p *projects.Project, pl *plan, in projects.Settings) error {
	if pl.entryErr != nil {
		return pl.entryErr
	}
	cfg := map[string]any{}
	p.Connector = pl.want
	if pl.want != nil {
		base, posted := map[string]any{}, in.Config
		if pl.connChanged {
			posted = nil
		} else {
			json.Unmarshal(p.Config, &base)
		}
		var err error
		if cfg, err = projects.ApplyConfig(base, pl.entry, posted); err != nil {
			return err
		}
		if err := projects.CheckSecrets(ctx, r, slug, cfg); err != nil {
			return err
		}
		pl.offer = projects.Offer{Verbs: pl.entry.Verbs, PublishIsNoop: pl.entry.PublishIsNoop}
		if v, ok := cfg["publish_is_noop"].(bool); ok { // the connector reads this key of the config; so does binding
			pl.offer.PublishIsNoop = v
		}
	}
	b, err := json.Marshal(cfg)
	p.Config = b
	return err
}

// recordConnector leaves the history row of a connector or config change; config values are not secrets (secrets are named, never held), so the journal keeps them.
func (s *Service) recordConnector(ctx context.Context, r projects.Repos, by contract.ActorID, old, now projects.Project) error {
	if projects.SameConn(old.Connector, now.Connector) && string(old.Config) == string(now.Config) {
		return nil
	}
	shape := func(p projects.Project) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"connector": p.Connector, "config": json.RawMessage(projects.OrObj(p.Config))})
		return b
	}
	return r.History().Record(ctx, integrations.HistoryEntry{Actor: int64(by), Kind: "config", Action: "project.connector", ProjectID: &now.ID,
		Summary: "the connector of " + now.Slug + " is now " + projects.ConnName(now.Connector) + " (was " + projects.ConnName(old.Connector) + ")", Before: shape(old), After: shape(now)})
}

func sha(b string) string { h := sha256.Sum256([]byte(b)); return hex.EncodeToString(h[:]) }

// evidenceFromForm builds projects.evidence from the settings form (the kind of proof a tester's pass rests on, pkg/proof). Empty kind: the owner chose "not declared", stored as
// {"kind":""}: the key's presence is the decision, so the seed's refill (pkg/seed) can tell it from {} (never set). Only a kind the product can judge is accepted; web needs the
// address its pages are opened on. Keys the kind does not use are not stored.
func evidenceFromForm(kind, rawURL, pages string) ([]byte, error) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		return []byte(`{"kind":""}`), nil
	}
	if !kinds.Known[kind] {
		return nil, contract.Refuse(422, "The evidence kind %q is not one the product can judge yet; choose one from the list, or leave it undeclared.", kind)
	}
	d := map[string]any{"kind": kind}
	if kind == "web" {
		u := strings.TrimSpace(rawURL)
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") || len(u) < 9 {
			return nil, contract.Refuse(422, "The evidence kind web needs the address of the site (http:// or https://), the pages a tester opens.")
		}
		d["url"] = u
		if p := projects.PageLines(pages); len(p) > 0 {
			d["pages"] = p
		}
	}
	return json.Marshal(d)
}
