package memfake

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// hostState is ao.code_hosts in memory, with the projects' picks (projects.code_host_id, repo) and their connector rows (connector, connector_config).
type hostState struct {
	rows  map[int64]integrations.CodeHost // Token, WebhookSecret and Projects are not kept here
	token map[int64]int64                 // host id -> token credential id
	hook  map[int64]int64                 // host id -> webhook secret credential id
	conns map[string]projConn             // project slug -> its connector row
	id    int64
}

// projConn is a project's connector columns.
type projConn struct {
	connector string
	config    []byte // JSON, so a copy of the state never shares a map
	host      int64
	repo      string
	hook      *bool
	hookText  string
}

func newHostState() hostState {
	return hostState{rows: map[int64]integrations.CodeHost{}, token: map[int64]int64{}, hook: map[int64]int64{}, conns: map[string]projConn{}}
}

func (h hostState) clone() hostState {
	h.rows, h.token, h.hook, h.conns = maps.Clone(h.rows), maps.Clone(h.token), maps.Clone(h.hook), maps.Clone(h.conns) // rows are replaced whole, their slices cloned on the way in and out
	return h
}

// PutConnector sets a project's connector configured by hand (projects.connector, connector_config), as the Settings page or the seed would.
func (s *Store) PutConnector(slug, connector string, cfg map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(cfg)
	pc := s.st.hosts.conns[slug]
	pc.connector, pc.config = connector, b
	s.st.hosts.conns[slug] = pc
}

type codeHosts repos

func hostUses(st *state, credID int64) []integrations.Use {
	var out []integrations.Use
	for hid, h := range st.hosts.rows {
		if st.hosts.token[hid] == credID && credID != 0 || st.hosts.hook[hid] == credID && credID != 0 {
			out = append(out, integrations.Use{Kind: integrations.UseCodeHost, Name: h.Name, Href: "/integrations/code-hosts#host-" + h.Name})
		}
	}
	slices.SortFunc(out, func(a, b integrations.Use) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// connectorUses is the store's rule for the projects' connectors: one configured by hand names the credential in its config's secrets; a project on a host uses the host's
// token, whatever config the row kept for a rollback.
func connectorUses(st *state, credID int64) []integrations.Use {
	var out []integrations.Use
	for slug, pc := range st.hosts.conns {
		hit := false
		if pc.host != 0 {
			_, live := st.hosts.rows[pc.host]
			hit = live && credID != 0 && st.hosts.token[pc.host] == credID
		} else {
			var cfg struct {
				Secrets map[string]any `json:"secrets"`
			}
			_ = json.Unmarshal(pc.config, &cfg)
			for _, v := range cfg.Secrets {
				hit = hit || v == st.creds[credID].Name && st.creds[credID].Name != ""
			}
		}
		if hit {
			out = append(out, integrations.Use{Kind: integrations.UseConnector, Name: slug, Project: slug, Href: "/projects/" + slug + "/settings"})
		}
	}
	return out
}

func (c codeHosts) fill(st *state, h integrations.CodeHost) integrations.CodeHost {
	h.Scopes = slices.Clone(h.Scopes)
	if id, ok := st.hosts.token[h.ID]; ok {
		cr := credentials(c).withScope(st, st.creds[id])
		h.Token = &cr
	}
	if id, ok := st.hosts.hook[h.ID]; ok {
		cr := credentials(c).withScope(st, st.creds[id])
		h.WebhookSecret = &cr
	}
	var slugs []string
	for slug, pc := range st.hosts.conns {
		if pc.host == h.ID {
			slugs = append(slugs, slug)
		}
	}
	slices.Sort(slugs)
	for _, slug := range slugs {
		if pc := st.hosts.conns[slug]; pc.hook != nil && *pc.hook {
			h.Hooked = append(h.Hooked, slug)
		}
		h.Projects = append(h.Projects, integrations.Use{Kind: integrations.UseCodeHost, Name: slug, Project: slug, Href: "/projects/" + slug + "/settings"})
	}
	return h
}

func (c codeHosts) List(ctx context.Context) ([]integrations.CodeHost, error) {
	var out []integrations.CodeHost
	repos(c).state(func(st *state) {
		for _, h := range st.hosts.rows {
			out = append(out, c.fill(st, h))
		}
	})
	slices.SortFunc(out, func(a, b integrations.CodeHost) int { return cmp.Compare(a.Name, b.Name) })
	return out, nil
}

func (c codeHosts) Get(ctx context.Context, name string) (integrations.CodeHost, error) {
	var got integrations.CodeHost
	found := false
	repos(c).state(func(st *state) {
		for _, h := range st.hosts.rows {
			if h.Name == name {
				got, found = c.fill(st, h), true
			}
		}
	})
	if !found {
		return got, contract.Refuse(404, "There is no code host %q.", name)
	}
	return got, nil
}

func (c codeHosts) Register(ctx context.Context, by int64, h integrations.CodeHost) (integrations.CodeHost, error) {
	st, err := repos(c).writer()
	if err != nil {
		return h, err
	}
	if !st.actors[by] {
		return h, contract.Refuse(500, "actor %d does not exist", by)
	}
	for _, x := range st.hosts.rows {
		if x.Name == h.Name {
			return h, contract.Refuse(422, "A code host named %s is already registered; pick another name, or set its token on its card.", h.Name)
		}
	}
	st.hosts.id++
	h.ID = st.hosts.id
	row := h
	row.Token, row.WebhookSecret, row.Projects, row.Scopes, row.Bot, row.LastCheck = nil, nil, nil, nil, "", integrations.Check{}
	st.hosts.rows[h.ID] = row
	return c.fill(st, row), nil
}

func (c codeHosts) host(st *state, id int64) (integrations.CodeHost, error) {
	h, ok := st.hosts.rows[id]
	if !ok {
		return h, contract.Refuse(404, "There is no such code host or project.")
	}
	return h, nil
}

func (c codeHosts) SetToken(ctx context.Context, id, credID int64) error {
	st, err := repos(c).writer()
	if err != nil {
		return err
	}
	if _, err := c.host(st, id); err != nil {
		return err
	}
	if _, ok := st.creds[credID]; !ok {
		return contract.Refuse(500, "credential %d does not exist", credID)
	}
	st.hosts.token[id] = credID
	return nil
}

func (c codeHosts) SetWebhookSecret(ctx context.Context, id int64, mount string) (integrations.Credential, error) {
	st, err := repos(c).writer()
	if err != nil {
		return integrations.Credential{}, err
	}
	if _, err := c.host(st, id); err != nil {
		return integrations.Credential{}, err
	}
	want := integrations.WebhookSecret(mount)
	var ref int64
	for cid, cr := range st.creds {
		if !st.gone[cid] && cr.Vault == want.Vault && (ref == 0 || cid < ref) {
			ref = cid
		}
	}
	if ref == 0 {
		st.credID++
		ref = st.credID
		want.ID = ref
		st.creds[ref] = want
	}
	st.hosts.hook[id] = ref
	return credentials(c).withScope(st, st.creds[ref]), nil
}

func (c codeHosts) RecordCheck(ctx context.Context, id int64, k integrations.Check, bot string, scopes []string, hc integrations.HostConfig) error {
	st, err := repos(c).writer()
	if err != nil {
		return err
	}
	h, err := c.host(st, id)
	if err != nil {
		return err
	}
	h.LastCheck, h.Bot, h.Scopes, h.HostConfig = k, bot, slices.Clone(scopes), hc
	st.hosts.rows[id] = h
	return nil
}

func (c codeHosts) Remove(ctx context.Context, id int64) error {
	st, err := repos(c).writer()
	if err != nil {
		return err
	}
	if _, err := c.host(st, id); err != nil {
		return err
	}
	delete(st.hosts.rows, id)
	delete(st.hosts.token, id)
	delete(st.hosts.hook, id)
	return nil
}

func (c codeHosts) Project(ctx context.Context, slug string) (integrations.ProjectCode, error) {
	var p integrations.ProjectCode
	found := false
	repos(c).state(func(st *state) {
		sc, ok := st.projects[slug]
		if !ok {
			return
		}
		found = true
		pc := st.hosts.conns[slug]
		p = integrations.ProjectCode{Project: sc, Connector: pc.connector, Repo: pc.repo, WebhookText: pc.hookText}
		if pc.hook != nil {
			v := *pc.hook
			p.Webhook = &v
		}
		if pc.host != 0 {
			p.Host = st.hosts.rows[pc.host].Name
		}
		if json.Unmarshal(pc.config, &p.Config) != nil || p.Config == nil {
			p.Config = map[string]any{}
		}
	})
	if !found {
		return p, contract.Refuse(404, "There is no project %q.", slug)
	}
	return p, nil
}

func (c codeHosts) AssignToProject(ctx context.Context, slug string, hostID int64, repo string, cfg map[string]any) error {
	st, err := repos(c).writer()
	if err != nil {
		return err
	}
	h, err := c.host(st, hostID)
	if err != nil {
		return err
	}
	if _, ok := st.projects[slug]; !ok {
		return contract.Refuse(404, "There is no such code host or project.")
	}
	b, err := json.Marshal(cfg)
	if err != nil || cfg == nil {
		return contract.Refuse(500, "the connector config cannot be written as JSON")
	}
	old := st.hosts.conns[slug]
	st.hosts.conns[slug] = projConn{connector: h.Module, config: b, host: hostID, repo: strings.TrimSpace(repo), hook: old.hook, hookText: old.hookText}
	return nil
}

func (c codeHosts) RecordWebhook(ctx context.Context, slug string, ok bool, text string) error {
	st, err := repos(c).writer()
	if err != nil {
		return err
	}
	if _, found := st.projects[slug]; !found {
		return contract.Refuse(404, "There is no such code host or project.")
	}
	pc := st.hosts.conns[slug]
	pc.hook, pc.hookText = &ok, text
	st.hosts.conns[slug] = pc
	return nil
}

func (c codeHosts) Unassign(ctx context.Context, slug string) error {
	st, err := repos(c).writer()
	if err != nil {
		return err
	}
	if _, ok := st.projects[slug]; !ok {
		return contract.Refuse(404, "There is no such code host or project.")
	}
	pc := st.hosts.conns[slug]
	pc.host, pc.repo, pc.hook, pc.hookText = 0, "", nil, ""
	st.hosts.conns[slug] = pc
	return nil
}
