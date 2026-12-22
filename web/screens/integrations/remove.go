package integrations

// The Remove dialog, one for every object of Integrations (design v3, "One lifecycle: Remove releases, then deletes"). A Remove button opens it (data-remove-dialog); it reads what
// holds the object from the service (one read, the same the release uses), shows each holder with its page, a picker for each replacement a holder needs, and posts "Release all and
// remove". The service holds every rule: this page parses, calls one service method, and shows the answer.

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/web/core"

	domain "agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
)

const removePath = "/integrations/remove"

// remover is what the dialog needs of one kind of object: its words, its read, its Remove, and the page it goes back to.
type remover struct {
	words  string
	back   string
	warn   string // what goes with the object for good
	plan   func(r *http.Request, name, model string) (svc.Plan, error)
	remove func(r *http.Request, by int64, name, model string, rep domain.Replacements) error
}

func (s *S) removers() map[domain.ObjectKind]remover {
	m := map[domain.ObjectKind]remover{}
	if s.ToolServers != nil {
		m[domain.ObjToolServer] = remover{"tool server", toolsPath, "The classes of its tools stay with the removed row.",
			func(r *http.Request, n, _ string) (svc.Plan, error) { return s.ToolServers.Removal(r.Context(), n) },
			func(r *http.Request, by int64, n, _ string, rep domain.Replacements) error {
				return s.ToolServers.RemoveWith(r.Context(), by, n, rep)
			}}
	}
	if s.SkillSources != nil {
		m[domain.ObjSkillSource] = remover{"skill source", skillsPath, "Its read-only copy on this box is deleted; its credential stays on the Credentials page.",
			func(r *http.Request, n, _ string) (svc.Plan, error) { return s.SkillSources.Removal(r.Context(), n) },
			func(r *http.Request, by int64, n, _ string, rep domain.Replacements) error {
				return s.SkillSources.RemoveWith(r.Context(), by, n, rep)
			}}
	}
	if s.Providers != nil {
		m[domain.ObjProvider] = remover{"model provider", providersPath, "Its models, its key and the key's vault entry (every version) are deleted for good.",
			func(r *http.Request, n, _ string) (svc.Plan, error) { return s.Providers.Removal(r.Context(), n) },
			func(r *http.Request, by int64, n, _ string, rep domain.Replacements) error {
				return s.Providers.RemoveWith(r.Context(), by, n, rep)
			}}
		m[domain.ObjModel] = remover{"model", providersPath, "Adding the same model again brings it back.",
			func(r *http.Request, n, model string) (svc.Plan, error) {
				return s.Providers.ModelRemoval(r.Context(), n, model)
			},
			func(r *http.Request, by int64, n, model string, rep domain.Replacements) error {
				return s.Providers.RemoveModel(r.Context(), by, n, model, rep)
			}}
	}
	if s.CodeHosts != nil {
		m[domain.ObjCodeHost] = remover{"code host", hostsPath, "Its bot token and the token's vault entry (every version) are deleted for good.",
			func(r *http.Request, n, _ string) (svc.Plan, error) { return s.CodeHosts.Removal(r.Context(), n) },
			func(r *http.Request, by int64, n, _ string, rep domain.Replacements) error {
				return s.CodeHosts.RemoveWith(r.Context(), by, n, rep)
			}}
	}
	if s.Targets != nil {
		m[domain.ObjTarget] = remover{"target", "/projects", "Its own MCP server goes with it when it is the project's and nothing else uses it.",
			func(r *http.Request, n, _ string) (svc.Plan, error) {
				project, target, ok := domain.SplitTargetKey(n)
				if !ok {
					return svc.Plan{}, contract.Refuse(404, "A target is named <project>/<target>.")
				}
				return s.Targets.Removal(r.Context(), project, target)
			},
			func(r *http.Request, by int64, n, _ string, _ domain.Replacements) error {
				project, target, _ := domain.SplitTargetKey(n)
				return s.Targets.Remove(r.Context(), by, project, target)
			}}
	}
	m[domain.ObjCredential] = remover{"credential", "/integrations/credentials", "Its value is destroyed in the vault, every version, for good.",
		func(r *http.Request, n, _ string) (svc.Plan, error) { return s.Credentials.Removal(r.Context(), n) },
		func(r *http.Request, by int64, n, _ string, rep domain.Replacements) error {
			return s.Credentials.RemoveWith(r.Context(), by, n, rep)
		}}
	return m
}

// holderVM is one holder as the dialog shows it: its words and page, and what Remove does to it.
type holderVM struct {
	Words, Href, Status, Reason string
	Need                        string // the kind of replacement it waits for ("" once picked or when it needs none)
	Open                        bool   // Remove cannot go on while it is
}

type pickerVM struct {
	Kind, Title string
	Who         string
	Options     []string
	Picked      string
}

type removeVM struct {
	Kind, Name, Model, Title string
	Warn                     string
	Holders                  []holderVM
	Live                     []useVM
	Pickers                  []pickerVM
	Blocked                  bool // nothing the owner picks lets it go on: a run that is going, a holder that cannot be released, nothing to move a holder to
	Unpicked                 bool // a replacement is still to be picked
	Refusal                  string
}

// holderWords is the words and page of a holder of any object.
func holderWords(u domain.Use) useVM {
	switch u.Kind {
	case domain.UseAgent:
		return useVM{"agent " + u.Name, u.Href}
	case domain.UseArchivedAgent:
		return useVM{"archived agent " + u.Name, u.Href}
	case domain.UseProject:
		return useVM{"project " + u.Name, u.Href}
	case domain.UseTarget:
		return useVM{"target " + u.Name + " of project " + u.Project, u.Href}
	case domain.UseEnvironment, domain.UseSlot, domain.UseLiveRun:
		return toolUseVM(u)
	}
	return useWordsVM(u)
}

// holderWordsOf is holderWords for the holders of one kind of object: a code host's holders that are code-host uses are the projects on it.
func holderWordsOf(obj domain.ObjectKind, u domain.Use) useVM {
	if obj == domain.ObjCodeHost && u.Kind == domain.UseCodeHost {
		return useVM{"project " + u.Name, u.Href}
	}
	return holderWords(u)
}

var kindWords = map[domain.ObjectKind]string{domain.ObjTarget: "target", domain.ObjToolServer: "tool server", domain.ObjCredential: "credential", domain.ObjModel: "model", domain.ObjCodeHost: "code host"}

func removeOf(rm remover, kind domain.ObjectKind, name, model string, p svc.Plan, picked domain.Replacements) removeVM {
	title := cmp.Or(p.Name, name) // the object's own name, which for a credential is not the vault path of the row the dialog is opened on
	if kind == domain.ObjModel {
		title = name + "/" + model
	}
	v := removeVM{Kind: string(kind), Name: name, Model: model, Title: rm.words + " " + title, Warn: rm.warn}
	for _, h := range p.Holders {
		hv := holderVM{Words: holderWordsOf(kind, h.Use).Words, Href: h.Href}
		switch {
		case h.Releasable:
			hv.Status = "will be released"
		case h.Needs != "" && picked[h.Needs] != "":
			hv.Status = "moves to " + picked[h.Needs]
		case h.Needs != "":
			hv.Status, hv.Open, hv.Need, hv.Reason = "needs a replacement", true, string(h.Needs), "pick another "+kindWords[h.Needs]+" below"
			if len(p.Choices[h.Needs]) == 0 { // nothing to pick: that, not the pick still to come, is what stops the Remove
				hv.Reason = "there is no other " + kindWords[h.Needs] + " to move it to: add one first"
				v.Blocked = true
			}
		default:
			hv.Status, hv.Open, hv.Reason = "cannot be released", true, h.Why
			v.Blocked = true
		}
		v.Holders = append(v.Holders, hv)
	}
	for _, u := range p.Live {
		v.Live = append(v.Live, toolUseVM(u))
		v.Blocked = true
	}
	for _, k := range p.Kinds() {
		var who []string
		for _, h := range p.Holders {
			if h.Needs == k {
				who = append(who, holderWordsOf(kind, h.Use).Words)
			}
		}
		v.Unpicked = v.Unpicked || picked[k] == ""
		v.Pickers = append(v.Pickers, pickerVM{Kind: string(k), Title: kindWords[k], Who: strings.Join(who, ", "), Options: p.Choices[k], Picked: picked[k]})
	}
	return v
}

// removeDialog is the dialog's body, to put in the modal: GET asks what holds the object, POST (removeGo) does it.
func (s *S) removeDialog(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.removeShow(w, r, u, "", nil, http.StatusOK)
}

func (s *S) removeShow(w http.ResponseWriter, r *http.Request, u *core.User, refusal string, picked domain.Replacements, status int) {
	if !s.owner(w, r, u, "remove it") {
		return
	}
	kind, name, model := domain.ObjectKind(r.FormValue("kind")), strings.TrimSpace(r.FormValue("name")), strings.TrimSpace(r.FormValue("model"))
	rm, ok := s.removers()[kind]
	if !ok {
		http.Error(w, "There is nothing of that kind to remove here.", http.StatusNotFound)
		return
	}
	p, err := rm.plan(r, name, model)
	if err != nil {
		http.Error(w, err.Error(), svc.Code(err))
		return
	}
	v := removeOf(rm, kind, name, model, p, picked)
	v.Refusal = refusal
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := s.tpl.ExecuteTemplate(w, "remove", v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// removeGo releases what holds the object and removes it, with the replacements picked; the answer is the page it goes back to, or the dialog again with the refusal.
func (s *S) removeGo(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "remove it") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	kind, name, model := domain.ObjectKind(r.PostForm.Get("kind")), strings.TrimSpace(r.PostForm.Get("name")), strings.TrimSpace(r.PostForm.Get("model"))
	rm, ok := s.removers()[kind]
	if !ok {
		http.Error(w, "There is nothing of that kind to remove here.", http.StatusNotFound)
		return
	}
	shown := name // what the list says was removed: read before the object is gone
	if p, err := rm.plan(r, name, model); err == nil && p.Name != "" {
		shown = p.Name
	}
	picked := domain.Replacements{}
	for _, k := range []domain.ObjectKind{domain.ObjToolServer, domain.ObjCredential, domain.ObjModel, domain.ObjCodeHost} {
		if v := strings.TrimSpace(r.PostForm.Get("replace_" + string(k))); v != "" {
			picked[k] = v
		}
	}
	if err := rm.remove(r, u.ID, name, model, picked); err != nil {
		var pd *svc.PartlyDone
		code := svc.Code(err)
		words := err.Error()
		if code == 500 && !errors.As(err, &pd) { // nothing was written before it stopped, or it would be a PartlyDone, which says what was
			words = "The database did not answer; nothing was changed."
		}
		r.Form = url.Values{"kind": {string(kind)}, "name": {name}, "model": {model}}
		s.removeShow(w, r, u, words, picked, code)
		return
	}
	back := rm.back
	if project, _, ok := domain.SplitTargetKey(name); kind == domain.ObjTarget && ok {
		back = svc.TargetsHref(project)
	}
	if kind == domain.ObjModel {
		back = providersPath + "/" + url.PathEscape(name) + "/models"
	}
	done := "?done=removed"
	if kind == domain.ObjCredential { // the Credentials list names what went: its rows share a vault path, so "a credential" would not say which
		done += "&removed=" + url.QueryEscape(shown)
	}
	http.Redirect(w, r, back+done, http.StatusSeeOther)
}

// cannotUses is the runs and holders a CannotRemove names, as the older pages list them.
func cannotUses(cr *domain.CannotRemove) []domain.Use {
	out := append([]domain.Use{}, cr.Live...)
	for _, h := range cr.Open {
		out = append(out, h.Use)
	}
	return out
}
