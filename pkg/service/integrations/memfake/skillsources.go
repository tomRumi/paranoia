package memfake

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// srcState is ao.skill_sources in memory, with the skill lists that name skills (agents' current versions and projects: text[] columns in Postgres).
type srcState struct {
	rows  map[int64]srcRow
	id    int64
	lists map[integrations.UseKind]map[string][]string // UseAgent | UseProject -> agent or project -> its skill list
}

type srcRow struct {
	s    integrations.SkillSource // Credential is not kept here
	cred int64                    // 0 = none (skill_sources.credential_id)
}

// newSrcState holds the local row migration 0729 inserts.
func newSrcState() srcState {
	return srcState{rows: map[int64]srcRow{1: {s: integrations.SkillSource{ID: 1, Name: integrations.LocalSource, Kind: integrations.SkillSourceLocal, Ref: "main"}}}, id: 1,
		lists: map[integrations.UseKind]map[string][]string{integrations.UseAgent: {}, integrations.UseProject: {}}}
}

func (s srcState) clone() srcState {
	s.rows = maps.Clone(s.rows) // a row is replaced whole
	l := map[integrations.UseKind]map[string][]string{}
	for k, v := range s.lists {
		l[k] = maps.Clone(v) // a list is replaced whole (PutSkillList)
	}
	s.lists = l
	return s
}

// PutSkillList sets the skill list of an agent's current version (UseAgent) or of a project (UseProject), as ao.agent_versions.skills and ao.projects.skills hold it.
func (s *Store) PutSkillList(kind integrations.UseKind, name string, skills []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.src.lists[kind] = maps.Clone(s.st.src.lists[kind])
	s.st.src.lists[kind][name] = slices.Clone(skills)
}

// DropSkillsOf takes the skills of the source out of the skill list of the agent or project, as a next version without them would (a bare name is local's).
func (s *Store) DropSkillsOf(kind integrations.UseKind, name, source string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.src.lists[kind] = maps.Clone(s.st.src.lists[kind])
	s.st.src.lists[kind][name] = slices.DeleteFunc(slices.Clone(s.st.src.lists[kind][name]), func(n string) bool {
		src, _, ok := strings.Cut(n, "/")
		return (ok && src == source) || (!ok && source == integrations.LocalSource)
	})
}

type skillSources repos

func (k skillSources) fill(st *state, r srcRow) integrations.SkillSource {
	s := r.s
	if r.cred != 0 {
		c := credentials(k).withScope(st, st.creds[r.cred])
		s.Credential = &c
	}
	return s
}

func (k skillSources) List(ctx context.Context) ([]integrations.SkillSource, error) {
	var out []integrations.SkillSource
	repos(k).state(func(st *state) {
		for _, r := range st.src.rows {
			out = append(out, k.fill(st, r))
		}
	})
	slices.SortFunc(out, func(a, b integrations.SkillSource) int {
		rank := func(s integrations.SkillSource) int { // local first
			if s.Kind == integrations.SkillSourceLocal {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.Name, b.Name))
	})
	return out, nil
}

func (k skillSources) Get(ctx context.Context, name string) (integrations.SkillSource, error) {
	var got integrations.SkillSource
	found := false
	repos(k).state(func(st *state) {
		for _, r := range st.src.rows {
			if r.s.Name == name {
				got, found = k.fill(st, r), true
			}
		}
	})
	if !found {
		return got, contract.Refuse(404, "There is no skill source %q.", name)
	}
	return got, nil
}

func (k skillSources) Add(ctx context.Context, by int64, s integrations.SkillSource) (integrations.SkillSource, error) {
	st, err := repos(k).writer()
	if err != nil {
		return s, err
	}
	if !st.actors[by] {
		return s, fmt.Errorf("actor %d does not exist", by) // Postgres: a foreign key
	}
	for _, r := range st.src.rows {
		if r.s.Name == s.Name {
			return s, contract.Refuse(422, "A skill source named %s already exists; pick another name.", s.Name)
		}
	}
	var cred int64
	if s.Credential != nil {
		if _, ok := st.creds[s.Credential.ID]; !ok {
			return s, contract.Refuse(422, "The credential picked for %s does not exist (any more); pick another.", s.Name)
		}
		cred = s.Credential.ID
	}
	st.src.id++
	s.ID, s.Kind, s.Head, s.LastFetch = st.src.id, integrations.SkillSourceGit, "", integrations.Check{}
	r := srcRow{s: s, cred: cred}
	r.s.Credential = nil
	st.src.rows[s.ID] = r
	return k.fill(st, r), nil
}

func (k skillSources) RecordFetch(ctx context.Context, id int64, head string, c integrations.Check) error {
	st, err := repos(k).writer()
	if err != nil {
		return err
	}
	r, ok := st.src.rows[id]
	if !ok {
		return contract.Refuse(404, "There is no such skill source.")
	}
	if head != "" {
		r.s.Head = head
	}
	r.s.LastFetch = c
	st.src.rows[id] = r
	return nil
}

func (k skillSources) Listers(ctx context.Context, source string) (map[string][]integrations.Use, error) {
	out := map[string][]integrations.Use{}
	repos(k).state(func(st *state) {
		for _, kind := range []integrations.UseKind{integrations.UseAgent, integrations.UseProject} {
			for who, list := range st.src.lists[kind] {
				seen := map[string]bool{}
				for _, n := range list {
					src, skill := integrations.LocalSource, n
					if a, b, ok := strings.Cut(n, "/"); ok {
						src, skill = a, b
					}
					if src != source || seen[skill] {
						continue
					}
					seen[skill] = true
					u := integrations.Use{Kind: kind, Name: who, Href: "/agents/" + who + "/config"}
					if kind == integrations.UseProject {
						u = integrations.Use{Kind: kind, Name: who, Project: who, Href: "/projects/" + who + "/settings"}
					}
					out[skill] = append(out[skill], u)
				}
			}
		}
	})
	for _, us := range out { // the store's ORDER BY skill, kind, name
		slices.SortFunc(us, func(a, b integrations.Use) int {
			return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
		})
	}
	return out, nil
}

func (k skillSources) Remove(ctx context.Context, id int64) error {
	st, err := repos(k).writer()
	if err != nil {
		return err
	}
	r, ok := st.src.rows[id]
	if !ok {
		return contract.Refuse(404, "There is no such skill source.")
	}
	if r.s.Kind == integrations.SkillSourceLocal {
		return contract.Refuse(409, "The local source is this box's own skills (skills.git) and cannot be removed.")
	}
	delete(st.src.rows, id)
	return nil
}

func (k skillSources) SetCredential(ctx context.Context, id int64, credID *int64) error {
	st, err := repos(k).writer()
	if err != nil {
		return err
	}
	r, ok := st.src.rows[id]
	if !ok {
		return contract.Refuse(404, "There is no such skill source.")
	}
	r.cred = 0
	if credID != nil {
		r.cred = *credID
	}
	st.src.rows[id] = r
	return nil
}

func (k skillSources) SetAllSkills(ctx context.Context, id int64, on bool) error {
	st, err := repos(k).writer()
	if err != nil {
		return err
	}
	r, ok := st.src.rows[id]
	if !ok {
		return contract.Refuse(404, "There is no such skill source.")
	}
	r.s.AllSkills = on
	st.src.rows[id] = r
	return nil
}

// skillSourceUses is the sources that name the credential id, as Use rows (the store's UsedBy reads skill_sources.credential_id).
func skillSourceUses(st *state, id int64) []integrations.Use {
	var out []integrations.Use
	for _, r := range st.src.rows {
		if r.cred == id {
			out = append(out, integrations.Use{Kind: integrations.UseSkillSource, Name: r.s.Name, Href: "/integrations/skills/" + r.s.Name})
		}
	}
	slices.SortFunc(out, func(a, b integrations.Use) int { return cmp.Compare(a.Name, b.Name) })
	return out
}
