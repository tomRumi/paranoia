package projects

// The project's credentials on its Overview (goal point 4): a read-only summary. They are declared, given values, rotated and removed on Resources → Credentials
// (web/screens/integrations, design v3 M3 §3.4), which the section and the project's Secrets tab link to with this project's filter. The summary shows each credential's class in
// words, the vault's version and time (GET /secrets/meta), and nothing of a value.

import (
	"context"
	"regexp"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/provision"
	"agent_orchestrator/pkg/wfbind"
	"agent_orchestrator/web/core"
)

// Vault is what the credentials summary asks of the broker (broker.AdminClient implements it): versions, never a value. Nil on an instance without a broker: the section says so.
type Vault interface {
	SecretMeta(ctx context.Context) ([]broker.SecretMeta, error)
}

var slugRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Broker is what the live app hands the projects screens: provisioning's calls and the secrets section's.
type Broker interface {
	provision.Admin
	Vault
}

// LiveDeps is the one place the running app's Deps are built (cmd/ao serve calls it), so the broker reaches provisioning and the Secrets section alike and a test can render what serve serves.
func LiveDeps(core *core.Server, db *pgxpool.Pool, adm Broker, mount string, cat wfbind.Catalog) Deps {
	d := Deps{Core: core, DB: db, Vault: adm, Catalog: cat, Prov: &provision.P{DB: db, Admin: adm, Mount: mount}}
	if p, ok := adm.(provision.Purger); ok {
		d.Purge = p
	}
	return d
}

type secretField struct{ Name, Ref string }

type secretVM struct {
	Name, Path    string
	Fields        []secretField
	Class, Words  string // the class's title and its words (pkg/domain/integrations): who reads it
	ReachesAgent  bool
	ConnectorOnly bool
	Holds         bool
	Version       int
	Updated, Used string
}

// declared is the project's credentials: its secret_refs rows below projects/<slug>/, grouped by vault path, without the ones Paranoia manages (expected-keys).
func (s *S) declared(ctx context.Context, slug string) ([]secretVM, error) {
	base := "projects/" + slug + "/"
	rows, err := s.DB.Query(ctx, `SELECT name, bao_path, bao_field, connector_only, kind FROM ao.secret_refs WHERE left(bao_path, $2) = $1 AND kind <> 'managed' AND session_chat IS NULL AND removed_at IS NULL ORDER BY bao_path, bao_field`, base, len(base))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byPath := map[string]*secretVM{}
	var order []string
	for rows.Next() {
		var ref, path, field, kind string
		var co bool
		if err := rows.Scan(&ref, &path, &field, &co, &kind); err != nil {
			return nil, err
		}
		v := byPath[path]
		if v == nil {
			c := integrations.CredentialClass(kind)
			v = &secretVM{Name: strings.TrimPrefix(path, base), Path: path, Class: c.Title(), Words: c.Words(), ReachesAgent: integrations.Credential{Class: c}.ReachesAgent()}
			byPath[path] = v
			order = append(order, path)
		}
		v.ConnectorOnly = v.ConnectorOnly || co
		v.Fields = append(v.Fields, secretField{Name: field, Ref: ref})
	}
	out := make([]secretVM, 0, len(order))
	for _, p := range order {
		out = append(out, *byPath[p])
	}
	return out, rows.Err()
}

// secretsData is the section's view: the declared secrets with the vault's word on each (version and time, never a value).
func (s *S) secretsData(ctx context.Context, slug string) map[string]any {
	d := map[string]any{"SecretsAvailable": s.Vault != nil}
	list, err := s.declared(ctx, slug)
	if err != nil {
		d["SecretsError"] = "The secrets cannot be listed: the database did not answer."
		return d
	}
	if s.Vault != nil && len(list) > 0 {
		meta, err := s.Vault.SecretMeta(ctx)
		if err != nil {
			d["SecretsError"] = "The vault's versions cannot be read now: " + err.Error()
		}
		byPath := map[string]broker.SecretMeta{}
		for _, m := range meta {
			byPath[m.Path] = m
		}
		for i := range list {
			if m, ok := byPath[list[i].Path]; ok && m.Version > 0 {
				list[i].Holds, list[i].Version = true, m.Version
				if m.UpdatedAt != nil {
					list[i].Updated = m.UpdatedAt.UTC().Format("2006-01-02 15:04")
				}
			}
			if m, ok := byPath[list[i].Path]; ok && m.LastUsedAt != nil {
				list[i].Used = m.LastUsedAt.UTC().Format("2006-01-02 15:04") + " by " + m.LastUsedBy
			}
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	d["Secrets"] = list
	return d
}
