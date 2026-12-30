package setup

// A project's settings (goals, limits, evidence, connector): the page and its save. Every rule a save is held to is in pkg/service/projects; this file parses the form, calls the
// service once and shows the answer.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/domain/projects"
	"agent_orchestrator/pkg/proof"
	"agent_orchestrator/pkg/proof/kinds"
	"agent_orchestrator/web/core"
)

func (s *S) projSettingsPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showProjSettings(w, r, u, 200, "", "")
}

type fixesKey struct{}

func (s *S) showProjSettings(w http.ResponseWriter, r *http.Request, u *core.User, status int, refusal, ok string) {
	slug := r.PathValue("slug")
	p, versions, err := s.Projects.Page(r.Context(), slug)
	if err != nil {
		var rf contract.Refusal
		if errors.As(err, &rf) {
			http.NotFound(w, r)
		} else {
			http.Error(w, "could not read the project: "+err.Error(), 500)
		}
		return
	}
	ev := proof.Parse(p.Evidence)
	goals := p.Goals
	if refusal != "" && r.PostForm.Has("goals") { // a refused Tags form carries none of the settings form
		ev = proof.Declared{Kind: r.PostForm.Get("evidence_kind"), URL: r.PostForm.Get("evidence_url"), Pages: projects.PageLines(r.PostForm.Get("evidence_pages"))}
		goals = r.PostForm.Get("goals")
		if r.PostForm.Has("shared_places") {
			p.SharedPlaces = r.PostForm.Get("shared_places")
		}
	}
	evKinds := []opt{{Value: "", Label: "not declared (no pass can be accepted)", On: ev.Kind == ""}}
	for _, k := range kinds.Built() {
		evKinds = append(evKinds, opt{Value: k, Label: proof.Describe(k), On: ev.Kind == k})
	}
	if ev.Kind != "" && !proof.Kinds[ev.Kind] { // stored, but not a kind the product can judge: shown as it is, so the owner sees and replaces it
		evKinds = append(evKinds, opt{Value: ev.Kind, Label: ev.Kind + " (its rule is not built: passes are refused)", On: true})
	}
	conn := s.connectorView(r.Context(), p)
	code := s.codeHostBox(r.Context(), slug)
	if code.OnHost {
		conn.OnHost = true // the connector is the host's: the typed box is not sent, so a save leaves it as it is
	}
	tags, err := s.projectTags(r.Context(), slug)
	if err != nil {
		http.Error(w, "could not read the tags: "+err.Error(), 500)
		return
	}
	s.page(w, r, u, status, slug+" settings", []core.Crumb{{Label: slug}, {Label: "Settings"}}, "project_settings", map[string]any{"Slug": slug, "Goals": goals, "MaxAgents": p.MaxAgents, "Rounds": roundsText(p.ReviewRounds), "WIP": p.WIPLimit, "Shared": p.SharedPlaces, "Active": p.Active, "System": p.System, "EvKinds": evKinds, "EvURL": ev.URL, "EvPages": strings.Join(ev.Pages, "\n"), "Conn": conn, "Refusal": refusal, "RefusalFixes": r.Context().Value(fixesKey{}), "Ok": ok, "Versions": versions, "Code": code, "Tags": tags,
		"ConnCreds": s.credNames(r.Context(), domain.For{Use: domain.UseConnector, Project: slug})})
}

func roundsText(rr *int) string {
	if rr == nil {
		return ""
	}
	return strconv.Itoa(*rr)
}

// settingsForm is the posted form as the service takes it. The connector section is carried only when the page sent it (connector_set; it does not when the installed connectors could
// not be listed): a form without it leaves the connector as it is.
func settingsForm(f map[string][]string) projects.Settings {
	get := func(k string) string {
		if v := f[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	ma, _ := strconv.Atoi(get("max_agents"))
	wip, _ := strconv.Atoi(get("wip_limit"))
	in := projects.Settings{Goals: get("goals"), MaxAgents: ma, WIPLimit: wip, ReviewRounds: get("review_rounds"), Active: get("active") == "on",
		EvidenceKind: get("evidence_kind"), EvidenceURL: get("evidence_url"), EvidencePages: get("evidence_pages"), Config: map[string]string{}}
	if v, sent := f["shared_places"]; sent && len(v) > 0 {
		in.SharedPlaces = &v[0]
	}
	if get("connector_set") != "" {
		in.Connector = &projects.Pick{Name: get("connector")}
	}
	for name := range f {
		if k, ok := strings.CutPrefix(name, "cfg_"); ok {
			in.Config[k] = get(name)
		}
	}
	return in
}

func (s *S) projSettingsSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		slug := r.PathValue("slug")
		err := s.Projects.SaveSettings(r.Context(), contract.ActorID(u.ID), slug, settingsForm(r.PostForm), "its settings")
		var un projects.Unready
		if errors.As(err, &un) { // the fix links ride on the request to the page that shows the refusal
			r, err = r.WithContext(context.WithValue(r.Context(), fixesKey{}, un.Fixes)), un.Refusal
		}
		s.after(w, r, u, err, 0, "/projects/"+slug+"/settings", s.showProjSettings)
	})(w, r, u)
}

// connView is the connector section of the settings page: the installed connectors to pick from (with their verbs), "none", and the config fields of the one the project has.
type connView struct {
	Options    []connOpt
	Fields     []cfgField
	Secrets    string
	Current    string
	Editable   bool   // the project's connector is in the list, so its keys are known and can be edited
	Unreadable string // why the installed connectors are not listed (no broker, the broker did not answer): then the page sends no connector_set and a save leaves the connector alone
	OnHost     bool   // the connector is built from a code host (codeHostBox): the typed box is not shown or sent
}

// codeHostVM is the project's code host box on its Settings page (design M3 §5.4): on a host (its repository, the webhook in words), configured by hand for a registered host's
// module and address ("Use code host <name> instead"), or neither. The picks are posted to the Integrations screen (/projects/<slug>/code-host...).
type codeHostVM struct {
	OnHost                       bool
	Host, HostURL, Repo, Webhook string
	WebhookOK                    bool
	Hand                         bool   // a connector configured by hand
	Connector                    string // projects.connector
	Match                        string // the registered host the hand-made config matches
	HandRepo, HandToken          string
	Hosts                        int // registered hosts
	Unreadable                   string
}

func (s *S) codeHostBox(ctx context.Context, slug string) codeHostVM {
	var v codeHostVM
	pc, err := s.CodeHosts.Project(ctx, slug)
	if err != nil {
		v.Unreadable = "The project's code host cannot be read: the database did not answer."
		return v
	}
	if hs, err := s.CodeHosts.List(ctx); err == nil {
		v.Hosts = len(hs)
	}
	v.Connector = pc.Connector
	if pc.Host != nil {
		v.OnHost, v.Host, v.HostURL, v.Repo = true, pc.Host.Name, pc.Host.WebURL, pc.Repo
		switch {
		case pc.Webhook == nil:
			v.Webhook = "No webhook yet: CI results are noticed on the engine's next look."
		default:
			v.Webhook, v.WebhookOK = pc.WebhookText, *pc.Webhook
		}
		return v
	}
	v.Hand = pc.Connector != ""
	if pc.Match != nil {
		v.Match, v.HandRepo, v.HandToken = pc.Match.Name, pc.HandRepo, pc.HandTk
	}
	return v
}

type connOpt struct {
	Name, Label string
	On          bool
}

func (s *S) connectorView(ctx context.Context, p projects.Project) connView {
	var cfg map[string]any
	json.Unmarshal(p.Config, &cfg)
	v := connView{Secrets: projects.SecretLines(cfg)}
	if p.Connector != nil {
		v.Current = *p.Connector
	}
	all, err := s.Projects.Installed(ctx)
	if errors.Is(err, projects.ErrNoBroker) {
		v.Unreadable = "This instance has no broker, so the installed connectors cannot be listed."
	} else if err != nil {
		v.Unreadable = "The broker did not list the installed connectors: " + err.Error()
	}
	for _, o := range all {
		if o.Provider { // a model provider module serves no project (design M3 §4.1)
			continue
		}
		v.Options = append(v.Options, connOpt{Name: o.Name, Label: o.Name + " (offers " + strings.Join(o.Verbs, ", ") + ")", On: o.Name == v.Current})
		if o.Name == v.Current {
			v.Fields, v.Editable = cfgFields(o, cfg), true
		}
	}
	if v.Current != "" && !v.Editable { // the connector it has is always shown, listed or not
		v.Options = append(v.Options, connOpt{Name: v.Current, Label: v.Current + " (not in the list of installed connectors)", On: true})
	}
	return v
}

// credNames is the picker's list (Credentials.Choices) as names, for the MCP box's credential fields and the connector's ENV=name lines: tool credentials of this project and shared
// ones, never a managed one, a secret file or another project's.
func (s *S) credNames(ctx context.Context, f domain.For) []string {
	cs, err := s.Credentials.Choices(ctx, f)
	if err != nil {
		return nil
	}
	var out []string
	for _, c := range cs {
		if f.Use == domain.UseConnector && c.Scope.Project != f.Project { // the connector box takes this project's own (secretsOfThisProject)
			continue
		}
		out = append(out, c.Name)
	}
	return out
}
