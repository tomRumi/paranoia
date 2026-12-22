package memfake

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/environment"
	"agent_orchestrator/pkg/domain/integrations"
)

// PutProject adds a project, as a row of ao.projects, and returns its scope.
func (s *Store) PutProject(slug string) integrations.Scope {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sc, ok := s.st.projects[slug]; ok {
		return sc
	}
	s.st.projID++
	sc := integrations.Scope{ProjectID: s.st.projID, Project: slug}
	s.st.projects[slug] = sc
	s.st.envs[slug] = s.st.env(slug, slug) // a project is made with its environment (store.GiveProjectEnv)
	return sc
}

// PutSystem adds the system project (kind system) with its environment, as the seed does; the one that is there when there is one.
func (s *Store) PutSystem(slug string) integrations.Scope {
	sc := s.PutProject(slug)
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.st.envs[slug]
	e.cur.ProjectKind = environment.SystemProject
	s.st.envs[slug] = e
	return sc
}

// PutUse records that u uses the credential id, as a provider, an MCP server, a connector config or an environment version would. A provider's and a tool server's use is a
// foreign key in Postgres, so it also blocks RemoveEntry, as there.
func (s *Store) PutUse(id int64, u integrations.Use) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.uses[id] = append(slices.Clone(s.st.uses[id]), u)
}

type credentials repos

// classByPath is migration 0725's insert trigger: a row declared with the default class (tool) at a path Paranoia manages, or under <mount>/providers/, gets that class.
func classByPath(c integrations.Credential) integrations.CredentialClass {
	if c.Class != integrations.ClassTool {
		return c.Class
	}
	if integrations.ManagedVaultPath(c.Vault.FullPath()) {
		return integrations.ClassManaged
	}
	if c.Vault.Mount != "projects" && strings.HasPrefix(c.Vault.Path, "providers/") {
		return integrations.ClassProviderKey
	}
	return c.Class
}

func (c credentials) withScope(st *state, cr integrations.Credential) integrations.Credential {
	cr.Scope = integrations.Scope{Project: integrations.ProjectOfVault(cr.Vault)}
	if cr.Scope.Project != "" {
		cr.Scope.ProjectID = st.projects[cr.Scope.Project].ProjectID
	}
	return cr
}

func (c credentials) List(ctx context.Context, f integrations.CredentialFilter) ([]integrations.Credential, error) {
	classes := f.Classes
	if len(classes) == 0 {
		classes = []integrations.CredentialClass{integrations.ClassTool, integrations.ClassBroker, integrations.ClassProviderKey, integrations.ClassFile}
	}
	if f.IncludeManaged {
		classes = append(slices.Clone(classes), integrations.ClassManaged)
	}
	var out []integrations.Credential
	repos(c).state(func(st *state) {
		for id, cr := range st.creds {
			if st.gone[id] || !slices.Contains(classes, cr.Class) {
				continue
			}
			p := integrations.ProjectOfVault(cr.Vault)
			if f.Scope != nil && ((f.Scope.Global() && cr.Vault.Mount == "projects") || (!f.Scope.Global() && (cr.Vault.Mount != "projects" || p != f.Scope.Project))) {
				continue
			}
			out = append(out, c.withScope(st, cr))
		}
	})
	slices.SortFunc(out, func(a, b integrations.Credential) int {
		return cmp.Or(cmp.Compare(a.Vault.FullPath(), b.Vault.FullPath()), cmp.Compare(a.Vault.Field, b.Vault.Field), cmp.Compare(a.Name, b.Name))
	})
	return out, nil
}

func (c credentials) find(match func(integrations.Credential) bool, what string) (integrations.Credential, error) {
	var got integrations.Credential
	found := false
	repos(c).state(func(st *state) {
		for id, cr := range st.creds {
			if !st.gone[id] && match(cr) {
				got, found = c.withScope(st, cr), true
				return
			}
		}
	})
	if !found {
		return got, contract.Refuse(404, "there is no credential %s", what)
	}
	return got, nil
}

func (c credentials) Get(ctx context.Context, name string) (integrations.Credential, error) {
	return c.find(func(cr integrations.Credential) bool { return cr.Name == name }, name)
}

func (c credentials) ByID(ctx context.Context, id int64) (integrations.Credential, error) {
	return c.find(func(cr integrations.Credential) bool { return cr.ID == id }, "with that id")
}

func (c credentials) Declare(ctx context.Context, by int64, rows []integrations.Credential) ([]integrations.Credential, error) {
	st, err := repos(c).writer()
	if err != nil {
		return nil, err
	}
	if !st.actors[by] {
		return nil, fmt.Errorf("actor %d does not exist", by)
	}
	out := make([]integrations.Credential, 0, len(rows))
	for _, r := range rows {
		for id, have := range st.creds {
			if !st.gone[id] && have.Name == r.Name {
				return nil, contract.Refuse(422, "A credential or field named %s already exists; give it a value on its line, or pick another name.", r.Name)
			}
		}
		st.credID++
		r.ID, r.Class, r.Value, r.UsedBy = st.credID, classByPath(r), integrations.ValueMeta{}, nil
		st.creds[r.ID] = r
		out = append(out, c.withScope(st, r))
	}
	return out, nil
}

func (c credentials) RemoveEntry(ctx context.Context, fullPath string) (int, error) {
	st, err := repos(c).writer()
	if err != nil {
		return 0, err
	}
	var ids []int64
	for id, cr := range st.creds {
		if cr.Vault.FullPath() != fullPath || st.gone[id] {
			continue
		}
		ids = append(ids, id)
	}
	for _, id := range ids {
		st.gone[id] = true // a tombstone, as the store's removed_at: what a version names keeps its row
		delete(st.uses, id)
	}
	return len(ids), nil
}

func (c credentials) UsedBy(ctx context.Context, refs []integrations.Credential) (map[int64][]integrations.Use, error) {
	out := map[int64][]integrations.Use{}
	repos(c).state(func(st *state) {
		for _, r := range refs {
			us := append(append(append(providerUses(st, r.ID), hostUses(st, r.ID)...), skillSourceUses(st, r.ID)...), append(connectorUses(st, r.ID), st.uses[r.ID]...)...)
			slices.SortStableFunc(us, func(a, b integrations.Use) int {
				return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
			}) // the store's ORDER BY kind, name
			if len(us) > 0 {
				out[r.ID] = us
			}
		}
	})
	return out, nil
}

type projects repos

func (p projects) Scopes(ctx context.Context) ([]integrations.Scope, error) {
	var out []integrations.Scope
	repos(p).state(func(st *state) {
		for _, sc := range st.projects {
			out = append(out, sc)
		}
	})
	slices.SortFunc(out, func(a, b integrations.Scope) int { return cmp.Compare(a.Project, b.Project) })
	return out, nil
}

func (p projects) Scope(ctx context.Context, slug string) (integrations.Scope, error) {
	var sc integrations.Scope
	var ok bool
	repos(p).state(func(st *state) { sc, ok = st.projects[slug] })
	if !ok {
		return integrations.Scope{}, contract.Refuse(404, "there is no project %q", slug)
	}
	return sc, nil
}
