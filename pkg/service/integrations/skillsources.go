package integrations

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// SkillStore is what the skill sources service asks of the skills store on this box (pkg/skills Store, wired by cmd/ao): git runs only there (ops/skills/skills.sh).
type SkillStore interface {
	// LocalHead is the commit main of skills.git is at: what the next run mounts at /skills (cmd/ao walls.go skillMounts).
	LocalHead(ctx context.Context) (string, error)
	// Mirror fetches the git source name from url (token "" for a public repository) and returns the commit the branch ref is at. Its error is in words and never carries the token.
	Mirror(ctx context.Context, name, url, ref, token string) (string, error)
	// Probe is the read-only check of the git source at url: the commit its branch ref is at (git ls-remote), with nothing fetched. Its error is in words and never carries the token.
	Probe(ctx context.Context, url, ref, token string) (string, error)
	// Export makes (once per commit) the read-only export of the source's commit and returns its directory.
	Export(ctx context.Context, source, commit string) (string, error)
	// Skills names the skills of an export, with the one line of each (a skill that is a symbolic link is not one).
	Skills(exportDir string) []integrations.Skill
	// Read is one skill's SKILL.md of an export (plain files only).
	Read(exportDir, name string) (string, error)
	// Drop deletes a removed git source's mirror and exports.
	Drop(name string) error
}

// SkillSourceBroker is what the service asks of the broker (pkg/broker SkillSourceBroker): the token of a source's credential for ONE fetch (POST /skillsource/<name>/git),
// read from the vault there and recorded as a hand-out. The app uses it for that one mirror call and keeps it nowhere.
type SkillSourceBroker interface {
	SkillSourceToken(ctx context.Context, name string) (string, error)
}

// SkillSources is the service behind Resources → Skills (design M3 §6.2). A token goes only from the broker to one git call: never into a row, a history entry, an
// error or a log.
type SkillSources struct {
	UoW         integrations.UnitOfWork
	Store       SkillStore        // nil: this instance has no skills store (AO_SKILLS_DIR unset); lists say so, fetches are refused in words
	Broker      SkillSourceBroker // nil: no broker; a source with a credential cannot be fetched (said in words)
	Credentials *Credentials      // the picker's rule for the source's credential (Choices, AllowedByName)
	Agents      AgentMover        // Remove writes the agents' next versions without the source's skills; nil: an agent that lists one refuses the Remove
	Now         func() time.Time
}

func (s *SkillSources) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// NoSkillStore is the words of an instance without a skills store.
const NoSkillStore = "This instance has no skills store (AO_SKILLS_DIR is not set), so runs are given no skills and no source can be fetched."

// SkillSourceHref is the page of a source.
func SkillSourceHref(name string) string { return "/integrations/skills/" + name }

// SourceListing is a source with the skills of its head (what a run would be given from it) or, when they cannot be read, why in words.
type SourceListing struct {
	Source integrations.SkillSource
	Head   string // the commit the skills are of: main's head for local (live), the last fetched one for a git source; "" = none
	Skills []integrations.Skill
	Words  string // why the skills are not listed ("" = they are)
}

// List is every source (local first) with its skills.
func (s *SkillSources) List(ctx context.Context) ([]SourceListing, error) {
	srcs, err := s.UoW.Read().SkillSources().List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]SourceListing, 0, len(srcs))
	for _, src := range srcs {
		out = append(out, s.listing(ctx, src))
	}
	return out, nil
}

// Get is one source with its skills, each with the agents and projects whose lists name it.
func (s *SkillSources) Get(ctx context.Context, name string) (SourceListing, error) {
	src, err := s.UoW.Read().SkillSources().Get(ctx, name)
	if err != nil {
		return SourceListing{}, err
	}
	l := s.listing(ctx, src)
	by, err := s.UoW.Read().SkillSources().Listers(ctx, name)
	if err != nil {
		return l, err
	}
	for i := range l.Skills {
		l.Skills[i].ListedBy = by[l.Skills[i].Name]
	}
	return l, nil
}

// head is the commit a source's skills are read at.
func (s *SkillSources) head(ctx context.Context, src integrations.SkillSource) (string, error) {
	if src.Kind == integrations.SkillSourceLocal {
		h, err := s.Store.LocalHead(ctx)
		if err != nil {
			return "", fmt.Errorf("The skills repository cannot be read: %v", err)
		}
		return h, nil
	}
	if src.Head == "" {
		if !src.LastFetch.At.IsZero() && !src.LastFetch.OK { // a fetch was tried and failed: the failure says so, "not fetched yet" would contradict it
			return "", fmt.Errorf("No skills are listed because the last fetch failed.")
		}
		return "", fmt.Errorf("Not fetched yet: press Fetch now.")
	}
	return src.Head, nil
}

func (s *SkillSources) listing(ctx context.Context, src integrations.SkillSource) SourceListing {
	l := SourceListing{Source: src}
	if s.Store == nil {
		l.Words = NoSkillStore
		return l
	}
	h, err := s.head(ctx, src)
	if err != nil {
		l.Words = err.Error()
		return l
	}
	l.Head = h
	dir, err := s.Store.Export(ctx, src.Name, h)
	if err != nil {
		l.Words = "The skills of commit " + short(h) + " cannot be read: " + err.Error()
		return l
	}
	l.Skills = s.Store.Skills(dir)
	for i := range l.Skills {
		l.Skills[i].Source = src.Name
	}
	return l
}

func short(c string) string { return c[:min(12, len(c))] }

// CredentialChoices is the credential picker of a source: tool credentials shared by every project (a source is the box's, not a project's), never a managed one.
func (s *SkillSources) CredentialChoices(ctx context.Context) ([]integrations.Credential, error) {
	if s.Credentials == nil {
		return nil, nil
	}
	return s.Credentials.Choices(ctx, integrations.For{Use: integrations.UseSkillSource})
}

// SetAllSkills turns a source's "Every run gets all its skills" switch on or off, with a history row (nothing is written when it already is as asked). Runs started after it are
// given the skills of the source at the commit they use; a run already started keeps its plan.
func (s *SkillSources) SetAllSkills(ctx context.Context, by int64, name string, on bool) error {
	return s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		src, err := r.SkillSources().Get(ctx, name)
		if err != nil || src.AllSkills == on {
			return err
		}
		if err := r.SkillSources().SetAllSkills(ctx, src.ID, on); err != nil {
			return err
		}
		state := "off: only the skills an agent or a project lists are given"
		if on {
			state = "on: every skill of the source is given to every run, at the commit the run uses"
		}
		before, _ := json.Marshal(map[string]any{"name": name, "all_skills": src.AllSkills})
		after, _ := json.Marshal(map[string]any{"name": name, "all_skills": on})
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "skillsource.all_skills", Link: SkillSourceHref(name), Before: before, After: after,
			Summary: fmt.Sprintf("skill source %s: every run gets all its skills, %s", name, state)})
	})
}

// SourceAdded is the outcome of Add: the source (kept whatever the fetch said) and its first fetch.
type SourceAdded struct {
	Source integrations.SkillSource
	Fetch  integrations.Check
}

// Add makes a git source (design M3 §6.2): in one unit of work the row and the history row, then the first fetch, whose outcome is kept on the row in words. A failed fetch
// keeps the source, so the owner fixes the address or the credential without losing it. cred "" is a public repository; else a credential's name from CredentialChoices,
// held to the same rule again here. ref "" is main.
func (s *SkillSources) Add(ctx context.Context, by int64, name, url, ref, cred string) (SourceAdded, error) {
	if ref == "" {
		ref = "main"
	}
	src := integrations.SkillSource{Name: name, Kind: integrations.SkillSourceGit, URL: url, Ref: ref}
	if err := src.Validate(); err != nil {
		return SourceAdded{}, err
	}
	if s.Store == nil {
		return SourceAdded{}, contract.Refuse(503, "%s", NoSkillStore)
	}
	if cred != "" {
		if s.Credentials == nil {
			return SourceAdded{}, contract.Refuse(503, "Credentials cannot be picked on this instance.")
		}
		c, err := s.Credentials.AllowedByName(ctx, cred, integrations.For{Use: integrations.UseSkillSource})
		if err != nil {
			return SourceAdded{}, err
		}
		src.Credential = &c
		if s.Broker == nil {
			return SourceAdded{}, contract.Refuse(503, "A source with a credential cannot be fetched on this instance: no broker is connected to read it.")
		}
	}
	summary := fmt.Sprintf("skill source %s added: %s, branch %s", name, url, ref)
	if src.Credential != nil {
		summary += ", credential " + src.Credential.Name + " (the value is not recorded)"
	} else {
		summary += ", no credential (a public repository)"
	}
	after, _ := json.Marshal(map[string]any{"name": name, "url": url, "ref": ref, "credential": cred})
	err := s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		var err error
		if src, err = r.SkillSources().Add(ctx, by, src); err != nil {
			return err
		}
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "skillsource.added", Summary: summary, Link: SkillSourceHref(name), After: after})
	})
	if err != nil {
		return SourceAdded{}, err
	}
	c, err := s.Fetch(ctx, name)
	return SourceAdded{Source: src, Fetch: c}, err
}

// Fetch brings a git source's mirror up to its branch's head (the token of its credential, when it has one, from the broker for this one call) and keeps the outcome on the
// row: the new head and how many skills it holds, or why it failed (the head it had is kept, so what was fetched before stays usable). It is the reachability check too.
// A fetch changes no run: a run that is going keeps what it was given, and runs get git sources' skills only from M4 on.
func (s *SkillSources) Fetch(ctx context.Context, name string) (integrations.Check, error) {
	src, err := s.UoW.Read().SkillSources().Get(ctx, name)
	if err != nil {
		return integrations.Check{}, err
	}
	if src.Kind == integrations.SkillSourceLocal {
		return integrations.Check{}, contract.Refuse(409, "The local source is this box's own skills: there is nothing to fetch. Edit them on the Skills page.")
	}
	if s.Store == nil {
		return integrations.Check{}, contract.Refuse(503, "%s", NoSkillStore)
	}
	c := integrations.Check{At: s.now()}
	head, err := s.fetch(ctx, src)
	if err != nil {
		head, c = "", integrations.Failed(integrations.KindSkillSource, name, "", err.Error(), c)
	} else if dir, xerr := s.Store.Export(ctx, name, head); xerr != nil {
		c = integrations.Failed(integrations.KindSkillSource, name, integrations.ClassInternal, "Fetched commit "+short(head)+", but it cannot be read: "+xerr.Error(), c)
		head = ""
	} else {
		n := len(s.Store.Skills(dir))
		c.OK, c.Text = true, fmt.Sprintf("Fetched branch %s at commit %s: %d skill%s.", src.Ref, short(head), n, map[bool]string{true: "", false: "s"}[n == 1])
	}
	if err := s.UoW.Do(ctx, func(ctx context.Context, r integrations.Repos) error {
		return r.SkillSources().RecordFetch(ctx, src.ID, head, c)
	}); err != nil {
		return c, err
	}
	return c, nil
}

func (s *SkillSources) fetch(ctx context.Context, src integrations.SkillSource) (string, error) {
	token, err := s.token(ctx, src)
	if err != nil {
		return "", err
	}
	return s.Store.Mirror(ctx, src.Name, src.URL, src.Ref, token)
}

// token is the source's credential's value for ONE git call ("" for a public source), from the broker.
func (s *SkillSources) token(ctx context.Context, src integrations.SkillSource) (string, error) {
	if src.Credential == nil {
		return "", nil
	}
	if s.Broker == nil {
		return "", fmt.Errorf("its credential %s cannot be read: no broker is connected", src.Credential.Name)
	}
	token, err := s.Broker.SkillSourceToken(ctx, src.Name)
	if err != nil {
		return "", fmt.Errorf("the broker did not hand out its credential %s: %v", src.Credential.Name, strings.TrimSuffix(err.Error(), "."))
	}
	return token, nil
}

// Probe is the Check of a git source from its credential's page: a read-only look (git ls-remote of its branch) with the credential's token. Unlike Fetch it moves nothing: the
// mirror, the head and the last fetch stay as they are, so the answer is returned and not recorded.
func (s *SkillSources) Probe(ctx context.Context, name string) (integrations.Check, error) {
	src, err := s.UoW.Read().SkillSources().Get(ctx, name)
	if err != nil {
		return integrations.Check{}, err
	}
	if src.Kind == integrations.SkillSourceLocal {
		return integrations.Check{}, contract.Refuse(409, "The local source is this box's own skills: there is nothing to check.")
	}
	if s.Store == nil {
		return integrations.Check{}, contract.Refuse(503, "%s", NoSkillStore)
	}
	c := integrations.Check{At: s.now()}
	token, err := s.token(ctx, src)
	var head string
	if err == nil {
		head, err = s.Store.Probe(ctx, src.URL, src.Ref, token)
	}
	if err != nil {
		return integrations.Failed(integrations.KindSkillSource, name, "", err.Error(), c), nil
	}
	c.OK, c.Text = true, fmt.Sprintf("The source answers: branch %s is at commit %s. Nothing was fetched.", src.Ref, short(head))
	return c, nil
}

// Skill is one skill of a source's head and its SKILL.md.
func (s *SkillSources) Skill(ctx context.Context, source, name string) (integrations.Skill, string, error) {
	l, err := s.Get(ctx, source)
	if err != nil {
		return integrations.Skill{}, "", err
	}
	if l.Words != "" {
		return integrations.Skill{}, "", contract.Refuse(409, "%s", l.Words)
	}
	i := slices.IndexFunc(l.Skills, func(k integrations.Skill) bool { return k.Name == name })
	if i < 0 {
		return integrations.Skill{}, "", contract.Refuse(404, "Skill source %s has no skill %q at commit %s.", source, name, short(l.Head))
	}
	dir, err := s.Store.Export(ctx, source, l.Head)
	if err != nil {
		return l.Skills[i], "", err
	}
	text, err := s.Store.Read(dir, name)
	return l.Skills[i], text, err
}

// plan is the removal of a source: the agents (current version) and the projects (environment) that list one of its skills. The local source is never removed.
func (s *SkillSources) plan(name string) planOf {
	return func(ctx context.Context, r integrations.Repos) (integrations.Removal, target, error) {
		src, err := r.SkillSources().Get(ctx, name)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		if src.Kind == integrations.SkillSourceLocal {
			return integrations.Removal{}, target{}, contract.Refuse(409, "The local source is this box's own skills (skills.git) and cannot be removed.")
		}
		listers, err := r.SkillSources().Listers(ctx, name)
		if err != nil {
			return integrations.Removal{}, target{}, err
		}
		var uses []integrations.Use
		for _, us := range listers {
			for _, u := range us {
				if !slices.ContainsFunc(uses, func(x integrations.Use) bool { return x.Kind == u.Kind && x.Name == u.Name }) {
					uses = append(uses, u)
				}
			}
		}
		slices.SortFunc(uses, func(a, b integrations.Use) int {
			return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
		})
		return integrations.Classify(integrations.ObjSkillSource, name, uses), target{kind: integrations.ObjSkillSource, name: name, ids: []int64{src.ID}}, nil
	}
}

// Removal is what the Remove dialog shows for the source: the agents and projects that list its skills, each with its page.
func (s *SkillSources) Removal(ctx context.Context, name string) (Plan, error) {
	return plan(ctx, s.UoW, s.plan(name))
}

// Remove releases the agents and projects that list the source's skills (a new version of each without them) and removes the source. See RemoveWith.
func (s *SkillSources) Remove(ctx context.Context, by int64, name string) error {
	return s.RemoveWith(ctx, by, name, nil)
}

// RemoveWith removes a git source: each agent's current version and each project's environment that lists one of its skills gets a next version without them (the agents are written
// first, each in its own unit; a version a running run holds is never touched). Then in one unit its row becomes a tombstone and a history row says what was released; then its
// mirror and exports are deleted from disk. Its credential stays (it is the Credentials page's to remove).
func (s *SkillSources) RemoveWith(ctx context.Context, by int64, name string, rep integrations.Replacements) error {
	err := remove(ctx, s.UoW, agentsOutside(s.Agents), by, rep, s.plan(name), func(ctx context.Context, r integrations.Repos, rem integrations.Removal) error {
		src, err := r.SkillSources().Get(ctx, name)
		if err != nil {
			return err
		}
		if err := r.SkillSources().Remove(ctx, src.ID); err != nil {
			return err
		}
		before, _ := json.Marshal(map[string]any{"name": name, "url": src.URL, "ref": src.Ref, "head": src.Head})
		return r.History().Record(ctx, integrations.HistoryEntry{Actor: by, Kind: "config", Action: "skillsource.removed", Link: "/integrations/skills", Before: before,
			Summary: fmt.Sprintf("skill source %s (%s) removed (%s); its read-only copy on this box is deleted", name, src.URL, releasedWords(rem))})
	})
	if err != nil || s.Store == nil {
		return err
	}
	if err := s.Store.Drop(name); err != nil {
		return contract.Refuse(500, "Skill source %s was removed, but its copy on this box was not deleted: %v", name, err)
	}
	return nil
}

// Resolve places the skills a run is given (design M3 §6.3; the launcher's Skills hook, cmd/ao skillMounts, and the Environment form's skill picker call it): each name of
// the agent's and the project's lists (a bare name is local's, <source>/<skill> another source's) with the commit its source is at (local: main's head; a git source: its
// last fetch) and that commit's export. A name that cannot be placed (Missing says each) is refused in the words of the first; a store that cannot be read is refused as
// such. Duplicates are given once; the order is the lists' order.
func (s *SkillSources) Resolve(ctx context.Context, names []string) ([]integrations.ResolvedSkill, error) {
	return s.ResolveAll(ctx, names, nil)
}

// ResolveAll is Resolve for a run whose plan also names sources that give every run all their skills (environment.RunPlan.Sources): after the listed names, every skill each of
// those sources holds at its commit (a source never fetched holds none yet), each once. A bare name two of them would mount is refused naming both, as for listed names.
func (s *SkillSources) ResolveAll(ctx context.Context, names, sources []string) ([]integrations.ResolvedSkill, error) {
	out, miss, err := s.placeAll(ctx, names, sources)
	if err == nil && len(miss) > 0 {
		err = miss[0]
	}
	return out, err
}

// Missing is readiness's question ("can a run be given these skills?") answered by the one resolver the launcher places them with (place): the words of each name that
// cannot be placed, naming its source (nil: every one can). err is the store or a source's export that cannot be read now (it may read later); a missing skill is never one.
func (s *SkillSources) Missing(ctx context.Context, names []string) ([]string, error) {
	return s.MissingAll(ctx, names, nil)
}

// MissingAll is Missing for a run whose plan also names sources that give every run all their skills (ResolveAll).
func (s *SkillSources) MissingAll(ctx context.Context, names, sources []string) ([]string, error) {
	_, miss, err := s.placeAll(ctx, names, sources)
	if err != nil {
		return nil, err
	}
	var words []string
	for _, m := range miss {
		words = append(words, m.Error())
	}
	return words, nil
}

// place is the one resolution of skill names: out the placed skills, miss a refusal in words for each name the configuration cannot give (not a skill name, a source that
// does not exist or was never fetched, a skill its source does not hold at its commit, two skills that would be mounted under one name), err what this box cannot read now (no store, local's head, an export).
func (s *SkillSources) place(ctx context.Context, names []string) (out []integrations.ResolvedSkill, miss []error, err error) {
	return s.placeAll(ctx, names, nil)
}

// placeAll is place with the skills of the sources that give every run all their skills added after the listed names.
func (s *SkillSources) placeAll(ctx context.Context, names, sources []string) (out []integrations.ResolvedSkill, miss []error, err error) {
	if s.Store == nil {
		return nil, nil, contract.Refuse(503, "%s", NoSkillStore)
	}
	srcs, seen, mounted := map[string]sourceAt{}, map[string]bool{}, map[string]string{} // mounted: a skill's mount name -> the name that took it
	// A switched-on source gives what is not given yet: the listed names come first, then the sources in their order (local first), and a skill whose mount name is already
	// taken is left out, not refused (the library holds copies of the local skills the roles list; turning it on must not stop their runs). Clashes between listed names stay refusals.
	given := map[string]bool{}
	for _, n := range names {
		if _, skill, perr := integrations.ParseSkillName(n); perr == nil {
			given[skill] = true
		}
	}
	for _, src := range sources {
		at, err := s.sourceAt(ctx, src)
		if err != nil {
			return nil, nil, err
		}
		srcs[src] = at
		if at.words != "" { // not fetched yet (or the source is gone): it holds no skill to give
			continue
		}
		for _, k := range at.skills {
			if !given[k.Name] {
				given[k.Name] = true
				names = append(names, integrations.QualifiedSkill(src, k.Name))
			}
		}
	}
	for _, n := range names {
		source, skill, perr := integrations.ParseSkillName(n)
		if perr != nil {
			miss = append(miss, contract.Refuse(422, "%s.", perr.Error()))
			continue
		}
		if seen[source+"/"+skill] {
			continue
		}
		seen[source+"/"+skill] = true
		at, ok := srcs[source]
		if !ok {
			if at, err = s.sourceAt(ctx, source); err != nil {
				return nil, nil, err
			}
			srcs[source] = at
		}
		switch {
		case at.words != "":
			miss = append(miss, contract.Refuse(at.code, "The skill %s cannot be given: %s", n, at.words))
		case !slices.ContainsFunc(at.skills, func(k integrations.Skill) bool { return k.Name == skill }):
			miss = append(miss, contract.Refuse(422, "The skill %s is not in skill source %s at commit %s.", n, source, short(at.commit)))
		case mounted[skill] != "":
			miss = append(miss, contract.Refuse(422, "Two skills are named %s (%s and %s): a run mounts each at /skills/<name>, so one of them must go from the agent's or the project's list.", skill, mounted[skill], n))
		default:
			mounted[skill] = n
			out = append(out, integrations.ResolvedSkill{Source: source, Name: skill, Commit: at.commit, ExportDir: at.dir})
		}
	}
	return out, miss, nil
}

// sourceAt is a source as place reads it: its commit, export and skills, or (words, code) why the configuration gives none of its skills.
type sourceAt struct {
	commit, dir string
	skills      []integrations.Skill
	words       string
	code        int
}

// sourceAt reads one source for place; err is only what this box cannot read now (the source's row, local's head, an export), never a configuration fault: only the store's
// "no such source" (a 404 refusal) is a miss.
func (s *SkillSources) sourceAt(ctx context.Context, source string) (sourceAt, error) {
	src, err := s.UoW.Read().SkillSources().Get(ctx, source)
	var rf contract.Refusal
	if errors.As(err, &rf) && rf.Code == 404 {
		return sourceAt{words: "it names the skill source " + source + ", which does not exist.", code: 422}, nil
	}
	if err != nil {
		return sourceAt{}, fmt.Errorf("The skill source %s cannot be read now: %w", source, err)
	}
	c, err := s.head(ctx, src)
	if err != nil {
		if src.Kind == integrations.SkillSourceLocal {
			return sourceAt{}, contract.Refuse(503, "Skill source %s: %v", source, err)
		}
		return sourceAt{words: "source " + source + ": " + err.Error(), code: 409}, nil
	}
	dir, err := s.Store.Export(ctx, source, c)
	if err != nil {
		return sourceAt{}, contract.Refuse(409, "The skills of source %s at %s cannot be read: %v", source, short(c), err)
	}
	return sourceAt{commit: c, dir: dir, skills: s.Store.Skills(dir)}, nil
}
