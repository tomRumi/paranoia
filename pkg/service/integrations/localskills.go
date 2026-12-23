package integrations

// A skill of the local source is written here, for the Skills page's editor, its New skill form and the deputy-owner's skills_save alike: each save is a commit on main of
// skills.git, made by who saved it, with a history row.

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// LocalSkillStore is the local skills store (pkg/skills Store).
type LocalSkillStore interface {
	// Text is the skill's SKILL.md on main; false when main has no such skill.
	Text(ctx context.Context, name string) (string, bool, error)
	// Save commits the SKILL.md on main as who and returns the commit.
	Save(ctx context.Context, name, text, who string) (string, error)
	// VersionCount is how many commits of main changed the skill's SKILL.md.
	VersionCount(ctx context.Context, name string) (int, error)
}

// LocalSkills writes the local skills.
type LocalSkills struct {
	UoW   integrations.UnitOfWork
	Store LocalSkillStore // nil: this instance has no skills store
}

// SkillWrite says which skills a save may write.
type SkillWrite int

const (
	SkillEdit      SkillWrite = iota // one main holds (the editor)
	SkillNew                         // one main does not hold (New skill)
	SkillNewOrEdit                   // either (the deputy-owner's save)
)

// SavedSkill is the outcome of a save.
type SavedSkill struct {
	Name    string
	Version int
	Commit  string
	New     bool
}

// SkillTextMax is the longest SKILL.md a save takes (a page shows no more of one).
const SkillTextMax = 256 << 10

var newSkillName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// describes reports whether a SKILL.md starts with a front matter that sets a description, the line a run's skill list is read from.
func describes(text string) bool {
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return false
	}
	front, _, ended := strings.Cut(rest, "\n---\n")
	if !ended {
		return false
	}
	for _, l := range strings.Split(front, "\n") {
		if v, ok := strings.CutPrefix(l, "description:"); ok && strings.Trim(strings.TrimSpace(v), `"'`) != "" {
			return true
		}
	}
	return false
}

// Save writes text as the SKILL.md of the local skill name, committed as who (the actor by).
func (s *LocalSkills) Save(ctx context.Context, by int64, who, name, text string, write SkillWrite) (SavedSkill, error) {
	out := SavedSkill{Name: name}
	if s.Store == nil {
		return out, contract.Refuse(503, "%s", NoSkillStore)
	}
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n")) + "\n"
	if text == "\n" {
		return out, contract.Refuse(422, "A skill's SKILL.md cannot be empty: a run told about the skill would find nothing to read.")
	}
	if len(text) > SkillTextMax {
		return out, contract.Refuse(422, "A skill's SKILL.md is at most %d KiB.", SkillTextMax>>10)
	}
	if name == "" || strings.HasPrefix(name, ".") || strings.ContainsAny(name, `/\`) {
		return out, contract.Refuse(422, "%q is not a skill of the source local: it is named without a folder or a source.", name)
	}
	old, found, err := s.Store.Text(ctx, name)
	if err != nil {
		return out, err
	}
	switch {
	case !found && write == SkillEdit:
		return out, contract.Refuse(404, "There is no skill %q on the skills repository's main.", name)
	case found && write == SkillNew:
		return out, contract.Refuse(422, "There is a skill named %q already: open it to change it, or use another name.", name)
	case !found && !newSkillName.MatchString(name):
		return out, contract.Refuse(422, "%q is not a name for a new skill: lower-case letters, digits and hyphens, at most 63, starting with a letter or digit.", name)
	case !found && !describes(text):
		return out, contract.Refuse(422, "Not saved: the new skill %q has no description. Start its SKILL.md with a front matter that says in one line when to use it: a line \"---\", a line \"description: ...\", a line \"---\".", name)
	case found && strings.TrimSpace(old) == strings.TrimSpace(text):
		n, _ := s.Store.VersionCount(ctx, name)
		return out, contract.Refuse(422, "Nothing changed: this is version %d.", n)
	}
	out.New = !found
	if out.Commit, err = s.Store.Save(ctx, name, text, who); err != nil {
		if _, words, ok := strings.Cut(err.Error(), "save: "); ok { // the store's own refusal
			return out, contract.Refuse(422, "Not saved: %s.", words)
		}
		return out, err
	}
	out.Version, _ = s.Store.VersionCount(ctx, name)
	err = s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "skill.saved", Link: "/skills/" + name,
			Summary: fmt.Sprintf("skill %s saved (version %d, commit %s)", name, out.Version, short(out.Commit))})
	})
	return out, err
}
