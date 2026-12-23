package main

import (
	"context"
	"errors"
	"strings"

	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/skills"
)

// skillSourceStore is this box's skills store (pkg/skills) as the Skill sources service needs it (integrations.SkillStore). The local source is skills.git exactly as runs
// mount it (main's head, export/<commit>/: skillMounts); a git source is its mirror beside it.
type skillSourceStore struct{ st *skills.Store }

var _ integrations.SkillStore = skillSourceStore{}

// skillSourceService is the service of the Skill sources page: nil store when this box has none (the page says so).
func skillSourceService(uow domain.UnitOfWork, st *skills.Store, b integrations.SkillSourceBroker, creds *integrations.Credentials) *integrations.SkillSources {
	svc := &integrations.SkillSources{UoW: uow, Broker: b, Credentials: creds}
	if st != nil {
		svc.Store = skillSourceStore{st}
	}
	return svc
}

// localSkillService is the one save of a local skill, of the pages and the deputy-owner's action: nil store when this box has none (both say so).
func localSkillService(uow domain.UnitOfWork, st *skills.Store) *integrations.LocalSkills {
	svc := &integrations.LocalSkills{UoW: uow}
	if st != nil {
		svc.Store = st
	}
	return svc
}

func (s skillSourceStore) LocalHead(ctx context.Context) (string, error) { return s.st.Head(ctx) }

// Mirror is the store's, its error in words: what the script said, without the command around it.
func (s skillSourceStore) Mirror(ctx context.Context, name, url, ref, token string) (string, error) {
	c, err := s.st.Mirror(ctx, name, url, ref, token)
	if err != nil {
		return "", errors.New(scriptWords(err))
	}
	return c, nil
}

// Probe is the store's read-only check, its error in words.
func (s skillSourceStore) Probe(ctx context.Context, url, ref, token string) (string, error) {
	c, err := s.st.Probe(ctx, url, ref, token)
	if err != nil {
		return "", errors.New(scriptWords(err))
	}
	return c, nil
}

func (s skillSourceStore) Export(ctx context.Context, source, commit string) (string, error) {
	d, err := s.st.ExportAt(ctx, source, commit)
	if err != nil {
		return "", errors.New(scriptWords(err))
	}
	return d, nil
}

// Skills lists an export as plain files (a remote's symbolic link is not a skill), with each one's line and the path a run reads it at.
func (s skillSourceStore) Skills(dir string) []domain.Skill {
	var out []domain.Skill
	for _, n := range skills.ListPlain(dir) {
		d, _ := skills.DescribePlain(dir, n)
		out = append(out, domain.Skill{Name: n, Description: d, Path: "/skills/" + n + "/SKILL.md"})
	}
	return out
}

func (s skillSourceStore) Read(dir, name string) (string, error) { return skills.ReadPlain(dir, name) }
func (s skillSourceStore) Drop(name string) error                { return s.st.DropMirror(name) }

// scriptWords is the last thing ops/skills/skills.sh said (its "verb: ..." lines), without "skills mirror: exit status 1:".
func scriptWords(err error) string {
	m := err.Error()
	if i := strings.Index(m, ": exit status "); i >= 0 {
		if j := strings.Index(m[i+2:], ": "); j >= 0 {
			m = m[i+2+j+2:]
		}
	}
	lines := strings.Split(strings.TrimSpace(m), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(l, "mirror: "), "export: "), "fatal: ")
	}
	return strings.Join(lines, "; ")
}
