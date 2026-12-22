package setup

// A local skill's editor (R46 item 2): its SKILL.md on the skills repository's main in the same editor as an agent's instructions. The list of the local skills is the skill source
// local's page (Resources → Skills), which links each skill here. A save is a new commit on main
// (pkg/skills Save, through ops/skills/skills.sh, the one place the product runs git), never a change in place: a run that is going keeps the commit it mounted, the next run mounts the new one.

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"agent_orchestrator/pkg/contract"
	domain "agent_orchestrator/pkg/domain/integrations"
	svc "agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/skills"
	"agent_orchestrator/web/core"
)

const noSkillsStore = "This instance has no skills store (AO_SKILLS_DIR is not set), so runs are given no skills and there is nothing to edit."

// skillCrumbs is where a local skill's editor sits: under the skill source local, whose page lists the skills (Resources → Skills).
func skillCrumbs(name string) []core.Crumb {
	local := svc.SkillSourceHref(domain.LocalSource)
	return []core.Crumb{{Label: "Resources"}, {Label: "Skills", Href: "/integrations/skills"}, {Label: domain.LocalSource, Href: local}, {Label: name}}
}

// skillText is the skill's SKILL.md on main's head ("" and false when main does not hold it).
func (s *S) skillText(ctx context.Context, name string) (string, bool, error) {
	dir, _, err := s.Skills.Mount(ctx)
	if err != nil {
		return "", false, err
	}
	if _, _, err := skills.Describe(dir, name); err != nil {
		return "", false, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, name, "SKILL.md"))
	return string(b), err == nil, err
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
	text, found, err := s.skillText(r.Context(), name)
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
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n")) + "\n"
	if strings.TrimSpace(text) == "" {
		return 0, contract.Refuse(422, "A skill's SKILL.md cannot be empty: a run told about the skill would find nothing to read.")
	}
	old, found, err := s.skillText(ctx, name)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, contract.Refuse(404, "There is no skill %q on the skills repository's main.", name)
	}
	if strings.TrimSpace(old) == strings.TrimSpace(text) {
		ver, _ := s.skillVersions(ctx, name)
		return 0, contract.Refuse(422, "Nothing changed: this is version %d.", ver)
	}
	commit, err := s.Skills.Save(ctx, name, text, u.Login)
	if err != nil {
		return 0, err
	}
	ver, _ := s.skillVersions(ctx, name)
	if _, err := s.DB.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary) VALUES ($1,'config','skill.saved',$2)`, u.ID, fmt.Sprintf("skill %s saved (version %d, commit %s)", name, ver, commit[:min(12, len(commit))])); err != nil {
		return 0, err
	}
	return ver, nil
}
