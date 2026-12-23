package integrations

// Resources → Skills (design v3 M3 §6.3): the git repositories skills come from. `local` is this box's skills.git (edited on the Skills page, mounted at /skills by
// every run); a git source is a read-only copy of a remote repository, added by its address with an optional tool credential, fetched when the owner presses Fetch now.
// Which agent or project gets which skill is the Agents and Environment pages' (M4/M5): here the lists that name a skill are shown, read only. A source's switch "Every run gets
// all its skills" is saved here.

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	domain "agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/web/core"
)

const skillsPath = "/integrations/skills"

type skillVM struct {
	Name, Desc, Href string
	Listed           []useVM
}

type sourceVM struct {
	Name, Kind, KindWords, URL, Ref, Cred, Head, Words, Href string
	Local, CanEdit, AllSkills                                bool
	Fetch                                                    checkVM
	Count                                                    int
	Skills                                                   []skillVM
}

type sourceFormVM struct{ Name, URL, Ref, Cred string }

type skillFormVM struct{ Name, Text string }

// newSkillText is what the New skill box starts with: the front matter a run's skill list is read from.
const newSkillText = "---\ndescription: \n---\n\n"

func skillHref(source, name string) string {
	if source == domain.LocalSource {
		return "/skills/" + name // the editor of the local skills (the Skills page)
	}
	return svc.SkillSourceHref(source) + "/" + name
}

func listerVM(u domain.Use) useVM {
	if u.Kind == domain.UseProject {
		return useVM{"project " + u.Name, u.Href}
	}
	return useVM{"agent " + u.Name, u.Href}
}

func sourceOf(l svc.SourceListing, owner bool) sourceVM {
	src := l.Source
	v := sourceVM{Name: src.Name, Kind: src.Kind, KindWords: src.KindWords(), URL: src.URL, Ref: src.Ref, Words: l.Words, Href: svc.SkillSourceHref(src.Name), Local: src.Kind == domain.SkillSourceLocal,
		Count: len(l.Skills), CanEdit: owner, AllSkills: src.AllSkills}
	if l.Head != "" {
		v.Head = l.Head[:min(12, len(l.Head))]
	}
	if v.Local {
		v.URL = "skills.git on this box"
	}
	if src.Credential != nil {
		v.Cred = domain.CredentialWords(src.Credential.Name)
		if !owner { // credential names are the owner's (as on the Credentials page)
			v.Cred = "a credential"
		}
	}
	if !v.Local { // the fetch's own words: the commit and the skill count, or why it failed
		v.Fetch = checkOf(domain.KindSkillSource, src.Name, src.LastFetch)
		v.Fetch.What = "Fetch"
	}
	for _, k := range l.Skills {
		sk := skillVM{Name: k.Name, Desc: k.Description, Href: skillHref(src.Name, k.Name)}
		for _, u := range k.ListedBy {
			sk.Listed = append(sk.Listed, listerVM(u))
		}
		v.Skills = append(v.Skills, sk)
	}
	return v
}

func (s *S) sourcesPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showSources(w, r, u, 200, sourceFormVM{Ref: "main"}, map[string]any{"Done": map[string]string{"removed": "Skill source removed, with its copy on this box.", "all_on": "Saved: every run gets all the skills of the source.", "all_off": "Saved: runs get only the skills an agent or a project lists from the source."}[r.URL.Query().Get("done")]})
}

func (s *S) showSources(w http.ResponseWriter, r *http.Request, u *core.User, status int, f sourceFormVM, data map[string]any) {
	ctx := r.Context()
	all, err := s.SkillSources.List(ctx)
	if err != nil {
		data["ListError"] = "The skill sources cannot be listed: the database did not answer."
	}
	var rows []sourceVM
	for _, l := range all {
		rows = append(rows, sourceOf(l, u.CanDecide()))
	}
	data["Sources"], data["F"] = rows, f
	if u.CanDecide() {
		cs, _ := s.SkillSources.CredentialChoices(ctx)
		var opts []credOpt
		for _, c := range cs {
			opts = append(opts, credOpt{Value: c.Name, Label: credLabel(c), On: c.Name == f.Cred})
		}
		data["Creds"] = opts
		data["NewCredential"] = "/integrations/credentials?next=" + url.QueryEscape(skillsPath)
	}
	s.show(w, r, u, status, "Skill sources", "skill_sources", data)
}

func (s *S) sourcePage(w http.ResponseWriter, r *http.Request, u *core.User) {
	q := r.URL.Query()
	s.showSource(w, r, u, 200, r.PathValue("source"), map[string]any{"Done": map[string]string{"added": "Skill source added and fetched. Its skills are below.", "fetched": "Fetched."}[q.Get("done")]})
}

func (s *S) showSource(w http.ResponseWriter, r *http.Request, u *core.User, status int, name string, data map[string]any) {
	l, err := s.SkillSources.Get(r.Context(), name)
	if err != nil {
		if svc.Code(err) == 404 {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "The database did not answer.", http.StatusServiceUnavailable)
		return
	}
	v := sourceOf(l, u.CanDecide())
	data["S"], data["Title"], data["CanEdit"] = v, name, u.CanDecide()
	if _, typed := data["New"]; !typed {
		data["New"] = skillFormVM{Text: newSkillText}
	}
	// A failed fetch is said once. Right after the press (?done=fetched) it is the banner, the outcome of that press, not covered by a "Fetched." bar; the row then points to it.
	// On any other visit it is the row's own words ("Last fetch"), with the fix links and Details, and no banner.
	if r.Method == http.MethodGet && r.URL.Query().Get("done") == "fetched" && v.Fetch.Checked && !v.Fetch.OK {
		bar := v.Fetch
		bar.ID = "src-fetch"
		data["Bar"], data["Done"] = bar, ""
		v.Fetch.SaidAbove = true
		data["S"] = v
	}
	s.Core.Render(w, r, u, status, core.Page{Title: "Skill source " + name, Crumbs: []core.Crumb{{Label: "Resources"}, {Label: "Skills", Href: skillsPath}, {Label: name}},
		Body: s.body("skill_source", data)})
}

func (s *S) sourceSkillPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	source, name := r.PathValue("source"), r.PathValue("skill")
	if source == domain.LocalSource {
		http.Redirect(w, r, skillHref(source, name), http.StatusSeeOther) // the local skills are read and edited on the Skills page
		return
	}
	k, text, err := s.SkillSources.Skill(r.Context(), source, name)
	if err != nil {
		code := svc.Code(err)
		if code == 404 {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), code)
		return
	}
	s.Core.Render(w, r, u, 200, core.Page{Title: "Skill " + source + "/" + name, Crumbs: []core.Crumb{{Label: "Resources"}, {Label: "Skills", Href: skillsPath}, {Label: source, Href: svc.SkillSourceHref(source)}, {Label: name}},
		Body: s.body("source_skill", map[string]any{"Source": source, "Name": name, "Desc": k.Description, "Text": text, "Qualified": k.Qualified()})})
}

func (s *S) sourceAdd(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "add a skill source") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f := sourceFormVM{Name: strings.TrimSpace(r.PostForm.Get("name")), URL: strings.TrimSpace(r.PostForm.Get("url")), Ref: strings.TrimSpace(r.PostForm.Get("ref")), Cred: r.PostForm.Get("cred")}
	a, err := s.SkillSources.Add(r.Context(), u.ID, f.Name, f.URL, f.Ref, f.Cred)
	if err != nil {
		msg := err.Error()
		if svc.Code(err) == 500 {
			msg = "The database did not answer; nothing was added."
		}
		if a.Source.ID != 0 { // the row is kept; only the fetch did not run
			http.Redirect(w, r, svc.SkillSourceHref(f.Name), http.StatusSeeOther)
			return
		}
		s.showSources(w, r, u, svc.Code(err), f, map[string]any{"Refusal": msg})
		return
	}
	if !a.Fetch.OK { // kept: the owner mends the address or the credential, or removes it; the page shows why
		http.Redirect(w, r, svc.SkillSourceHref(f.Name), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, svc.SkillSourceHref(f.Name)+"?done=added", http.StatusSeeOther)
}

// skillNew is the New skill form of the local source: a name and the SKILL.md, saved as the editor saves one.
func (s *S) skillNew(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "add a skill") {
		return
	}
	if err := parse(w, r, 1); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f := skillFormVM{Name: strings.TrimSpace(r.PostForm.Get("name")), Text: value(r, "text")}
	if _, err := s.LocalSkills.Save(r.Context(), u.ID, u.Login, f.Name, f.Text, svc.SkillNew); err != nil {
		msg := err.Error()
		if svc.Code(err) >= 500 && svc.Code(err) != 503 {
			msg = "The skill was not saved: " + msg
		}
		s.showSource(w, r, u, svc.Code(err), domain.LocalSource, map[string]any{"Refusal": msg, "New": f})
		return
	}
	http.Redirect(w, r, skillHref(domain.LocalSource, f.Name)+"?saved=1", http.StatusSeeOther)
}

func (s *S) sourceFetch(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "fetch a skill source") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	_, err := s.SkillSources.Fetch(r.Context(), name)
	if err != nil {
		if svc.Code(err) == 404 {
			http.NotFound(w, r)
			return
		}
		s.showSource(w, r, u, svc.Code(err), name, map[string]any{"Refusal": err.Error()})
		return
	}
	http.Redirect(w, r, svc.SkillSourceHref(name)+"?done=fetched", http.StatusSeeOther) // post/redirect/get: the stored fetch is the outcome, a reload posts nothing
}

// sourceAll saves a source's switch "Every run gets all its skills" (the checkbox is there when it is on); the history row is the service's.
func (s *S) sourceAll(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "change a skill source") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name, on := strings.TrimSpace(r.PostForm.Get("name")), r.PostForm.Get("all") != ""
	if err := s.SkillSources.SetAllSkills(r.Context(), u.ID, name, on); err != nil {
		if svc.Code(err) == 404 {
			http.NotFound(w, r)
			return
		}
		s.showSources(w, r, u, svc.Code(err), sourceFormVM{Ref: "main"}, map[string]any{"Refusal": err.Error()})
		return
	}
	done := "all_off"
	if on {
		done = "all_on"
	}
	http.Redirect(w, r, skillsPath+"?done="+done, http.StatusSeeOther)
}

func (s *S) sourceRemove(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !s.owner(w, r, u, "remove a skill source") {
		return
	}
	if err := parse(w, r, 0); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("name"))
	if err := s.SkillSources.Remove(r.Context(), u.ID, name); err != nil {
		if svc.Code(err) == 404 {
			http.NotFound(w, r)
			return
		}
		data := map[string]any{"Refusal": err.Error()}
		var cr *domain.CannotRemove
		if errors.As(err, &cr) {
			var uses []useVM
			for _, x := range cannotUses(cr) {
				uses = append(uses, holderWords(x))
			}
			data["InUse"] = uses
		}
		s.showSource(w, r, u, svc.Code(err), name, data)
		return
	}
	http.Redirect(w, r, skillsPath+"?done=removed", http.StatusSeeOther)
}
