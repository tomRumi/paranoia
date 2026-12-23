package setup

// A local skill's editor (R46 item 2): its SKILL.md on the skills repository's main in the same editor as an agent's instructions. The list of the local skills is the skill source
// local's page (Resources → Skills), which links each skill here. A save is a new commit on main
// (pkg/skills Save, through ops/skills/skills.sh, the one place the product runs git), never a change in place: a run that is going keeps the commit it mounted, the next run mounts the new one.

import (
	"context"
	"net/http"

	domain "agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

const noSkillsStore = "This instance has no skills store (AO_SKILLS_DIR is not set), so runs are given no skills and there is nothing to edit."

// skillCrumbs is where a local skill's editor sits: under the skill source local, whose page lists the skills (Resources → Skills).
func skillCrumbs(name string) []core.Crumb {
	local := svc.SkillSourceHref(domain.LocalSource)
	return []core.Crumb{{Label: "Resources"}, {Label: "Skills", Href: "/integrations/skills"}, {Label: domain.LocalSource, Href: local}, {Label: name}}
}

// skillVersions numbers the commits that changed the skill from the oldest (version 1) on, newest first, in the rows the versions box draws.
func (s *S) skillVersions(ctx context.Context, name string) (int, []versionRow) {
	vs, err := s.Skills.Versions(ctx, name)
	if err != nil {
		return 0, nil
	}
	var out []versionRow
	for i, v := range vs {
		out = append(out, versionRow{Version: len(vs) - i, Who: v.Who, At: v.At.UTC().Format("Jan 02 15:04 UTC"), Note: v.Commit[:min(12, len(v.Commit))] + " " + v.Subject})
	}
	return len(vs), out
}

func (s *S) skillPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.showSkill(w, r, u, 200, "", "")
}

func (s *S) showSkill(w http.ResponseWriter, r *http.Request, u *core.User, status int, refusal, ok string) {
	name := r.PathValue("name")
	if s.Skills == nil {
		http.Error(w, noSkillsStore, http.StatusNotFound)
		return
	}
	text, found, err := s.Skills.Text(r.Context(), name)
	if err != nil {
		http.Error(w, "the skills repository cannot be read: "+err.Error(), 503)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	if refusal != "" {
		text = r.PostForm.Get("instructions")
	}
	ver, vers := s.skillVersions(r.Context(), name)
	s.page(w, r, u, status, "Skill "+name, skillCrumbs(name), "instructions", map[string]any{"What": "Skill " + name, "Action": "/skills/" + name,
		"Text": text, "Version": ver, "Versions": vers, "Refusal": refusal, "Ok": ok,
		"Help": "The SKILL.md a run reads at /skills/" + name + "/SKILL.md when the agent or the project lists this skill; its description line is what ready.md shows."})
}

func (s *S) skillSave(w http.ResponseWriter, r *http.Request, u *core.User) {
	s.owner(func(w http.ResponseWriter, r *http.Request, u *core.User) {
		name := r.PathValue("name")
		if s.Skills == nil {
			http.Error(w, noSkillsStore, http.StatusConflict)
			return
		}
		ver, err := s.saveSkill(r.Context(), name, u, r.PostForm.Get("instructions"))
		s.after(w, r, u, err, ver, "/skills/"+name, s.showSkill)
	})(w, r, u)
}

func (s *S) saveSkill(ctx context.Context, name string, u *core.User, text string) (int, error) {
	local := &svc.LocalSkills{UoW: store.UnitOfWork{DB: s.DB}, Store: s.Skills}
	saved, err := local.Save(ctx, u.ID, u.Login, name, text, svc.SkillEdit)
	return saved.Version, err
}
