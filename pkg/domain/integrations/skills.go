package integrations

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"agent_orchestrator/pkg/contract"
)

// The kinds of skill source (migration 0729's CHECK).
const (
	SkillSourceLocal = "local" // skills.git on this box, edited on the Skills page
	SkillSourceGit   = "git"   // a read-only mirror of a remote git repository
)

// LocalSource is the name of the one local source: today's skills.git. An unqualified skill name means a skill of it.
const LocalSource = "local"

// SkillSource is a git repository of skills: "local" (skills.git on this box) or a read-only mirror of a remote (design M3 §6.1).
type SkillSource struct {
	ID         int64
	Name       string
	Kind       string      // local | git
	URL        string      // git: the clone address (no user or password in it); local: "" (its address for a restore is the setting skills_repo)
	Ref        string      // git: the branch followed (default main); local: main
	Credential *Credential // git over https to a private repository: class tool, shared; nil for none
	Head       string      // the commit the mirror (local: main) was at when last fetched; "" = never fetched
	LastFetch  Check
	AllSkills  bool // every run is given every skill of the source (skill_sources.all_skills, migration 0748), whatever the lists name
}

// Skill is one skill of a source's head.
type Skill struct {
	Source, Name, Description, Path string
	ListedBy                        []Use // the agents (current version) and projects whose skill lists name it (read only in M3)
}

// Qualified is the name an agent's or a project's list holds for it: <source>/<skill>; a local skill is listed by its bare name.
func (s Skill) Qualified() string { return QualifiedSkill(s.Source, s.Name) }

// QualifiedSkill names a skill of a source as the lists hold it: the bare name for local (what every list holds today), <source>/<skill> for any other.
func QualifiedSkill(source, skill string) string {
	if source == LocalSource {
		return skill
	}
	return source + "/" + skill
}

// ResolvedSkill is one skill of a run's selection placed: its source, the commit its source was at, and the export directory of that commit (design M3 §6.3, the M4 hook).
type ResolvedSkill struct {
	Source, Name, Commit, ExportDir string
}

var (
	skillSourceNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	skillNameRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`) // pkg/skills nameRe
	gitRefRe          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)
)

// ValidateSkillSourceName is migration 0729's CHECK, in words.
func ValidateSkillSourceName(name string) error {
	if !skillSourceNameRe.MatchString(name) {
		return contract.Refuse(422, "The name %q cannot be used: a lower-case letter, then lower-case letters, digits and hyphens, up to 31 characters (for example team-skills).", name)
	}
	return nil
}

// ValidGitRef is a branch name git takes and the script can pass as one argument: no "..", no leading "-", no ending ".lock" or "/".
func ValidGitRef(ref string) bool {
	return gitRefRe.MatchString(ref) && !strings.Contains(ref, "..") && !strings.Contains(ref, "//") && !strings.HasSuffix(ref, "/") && !strings.HasSuffix(ref, ".lock") && !strings.HasSuffix(ref, ".")
}

// ValidateSkillSourceURL holds a git source's address to what Paranoia fetches: https, or http to this box's loopback (the bundled Forgejo); never a path, file://, ssh or a
// transport git runs a program for, and never a user or password in the address (a credential is picked, so it lives in the vault and is not written into the mirror's config).
func ValidateSkillSourceURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || raw != strings.TrimSpace(raw) {
		return contract.Refuse(422, "The git address %q cannot be used: give the repository's https address, for example https://git.example.com/team/skills.git.", raw)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		if u.Scheme == "" {
			return contract.Refuse(422, "The git address %q cannot be used: give the repository's https address, for example https://git.example.com/team/skills.git.", raw)
		}
		return contract.Refuse(422, "Paranoia fetches skill sources over https only (not %s): give the repository's https address.", u.Scheme)
	}
	if u.Host == "" || u.Opaque != "" {
		return contract.Refuse(422, "The git address %q cannot be used: give the repository's https address, for example https://git.example.com/team/skills.git.", raw)
	}
	if u.User != nil {
		return contract.Refuse(422, "The git address must not hold a user name or password: pick a credential instead, so the token stays in the vault.")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return contract.Refuse(422, "The git address must have no query or fragment: give the repository's https address.")
	}
	if u.Scheme == "http" && !loopback(u.Hostname()) {
		return contract.Refuse(422, "Plain http is fetched only from this box itself (127.0.0.1, the bundled Forgejo): a token must not cross the network in the clear. Use the https address.")
	}
	return nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Validate holds a new git source to the rules (name, address, branch). The credential's class and scope are the Credentials rule's (Offered, For{Use: UseSkillSource}).
func (s SkillSource) Validate() error {
	if err := ValidateSkillSourceName(s.Name); err != nil {
		return err
	}
	if s.Kind != SkillSourceGit {
		return contract.Refuse(422, "Only a git source can be added: the local source is this box's own skills and there is one.")
	}
	if err := ValidateSkillSourceURL(s.URL); err != nil {
		return err
	}
	if !ValidGitRef(s.Ref) {
		return contract.Refuse(422, "The branch %q cannot be used: a git branch name such as main or release/skills.", s.Ref)
	}
	return nil
}

// KindWords says what the source is, as its card says it.
func (s SkillSource) KindWords() string {
	if s.Kind == SkillSourceLocal {
		return "The skills of this box. Edit them here; every save is a commit (who and when are kept)."
	}
	return "A read-only copy of a git repository. Edit the skills in that repository; Paranoia fetches it when you press Fetch now."
}

// ParseSkillName splits a name of an agent's or a project's skill list into its source and skill: an unqualified name is a skill of local (what every list holds today);
// <source>/<skill> is that source's. A name that is neither is an error in words.
func ParseSkillName(name string) (source, skill string, err error) {
	source, skill, ok := strings.Cut(name, "/")
	if !ok {
		source, skill = LocalSource, name
	}
	if !skillSourceNameRe.MatchString(source) || !skillNameRe.MatchString(skill) {
		return "", "", fmt.Errorf("%q is not a skill name: a skill of the local source by its name, or <source>/<skill>", name)
	}
	return source, skill, nil
}
