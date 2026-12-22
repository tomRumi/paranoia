package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/secrets"
)

// purge is POST /purge/<project>/<step>: one step of a project's delete, which provision.Delete asks for in this order and records as it goes (project_provision), so a retry
// skips what is done:
//
//	repo    the code-host repository (connector verb repo_delete, with the project's own connector secrets; only a code connector whose manifest names a repository);
//	memory  every note and page (hms tool purge, with the namespace's admin token), then the vault entry of its tokens, then the token file (which revokes them all);
//	vault   every entry under projects/<slug>/, for good.
//
// The vault goes last because the other two read their tokens from it. Each step skips what is already gone. The broker does not decide whether a project may be deleted: it
// purges only an archived project other than the system project.
func (a *Admin) purge(w http.ResponseWriter, r *http.Request) {
	slug, step := r.PathValue("project"), r.PathValue("step")
	ns, err := memory.ProjectNS(slug)
	var kind string
	if err != nil || strings.ContainsAny(slug, "/.") || a.B.Pool.QueryRow(r.Context(), `SELECT kind FROM ao.projects WHERE slug=$1 AND archived_at IS NOT NULL`, slug).Scan(&kind) != nil || kind == "system" {
		http.Error(w, "refused: only an archived project other than the system project is purged (archive it first)", http.StatusConflict)
		return
	}
	var said string
	switch step {
	case "repo":
		said, err = a.purgeRepo(r.Context(), slug)
	case "memory":
		said, err = a.purgeMemory(r.Context(), ns)
	case "vault":
		var gone []string
		gone, err = a.purgeVault(r.Context(), slug)
		said = strings.Join(gone, ", ")
	default:
		http.Error(w, "the steps are repo, memory and vault", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, shorten(err), http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]string{"said": said})
}

// purgeRepo deletes the project's repository when its connector is a code connector that names one; "" when there is none.
func (a *Admin) purgeRepo(ctx context.Context, slug string) (string, error) {
	var name *string
	if err := a.B.Pool.QueryRow(ctx, `SELECT connector FROM ao.projects WHERE slug=$1`, slug).Scan(&name); err != nil {
		return "", err
	}
	if name == nil {
		return "", nil // no connector, so no repository (and no need for a connector directory)
	}
	pc, status, err := a.projectConnector(ctx, slug)
	if status == http.StatusConflict {
		return "", nil // no connector
	} else if err != nil {
		return "", err
	}
	raw, err := a.Connectors.Run(ctx, pc.name, slug, "manifest", nil, pc.cfg, nil)
	if err != nil {
		return "", err
	}
	var m connector.Manifest
	if json.Unmarshal(raw, &m) != nil || m.Git == nil {
		return "", nil // a site connector, or a code connector with no repository named
	}
	if !m.Offers("repo_delete") {
		return "", fmt.Errorf("the connector %s names a repository but cannot delete it (no verb repo_delete); delete the repository on the code host, then take it out of the project's connector settings", pc.name)
	}
	// a repository another project also names is not this project's to delete (review MUST 2: a test project pointed at another's repository)
	var others string
	// each project's repository as its connector call has it: the code host's address and the picked repository for a project on a host (projectConnector), else its config's
	if err := a.B.Pool.QueryRow(ctx, `WITH e AS (SELECT p.slug, coalesce(p.repo, p.connector_config->>'repo') AS repo, coalesce(h.api_url, rtrim(p.connector_config->>'forgejo_url','/'), '') AS addr
			FROM ao.projects p LEFT JOIN ao.code_hosts h ON h.id=p.code_host_id)
		SELECT coalesce(string_agg(o.slug, ', ' ORDER BY o.slug), '') FROM e o, e me WHERE me.slug=$1 AND o.slug<>$1 AND o.repo = me.repo AND o.addr = me.addr`, slug).Scan(&others); err != nil {
		return "", err
	}
	if others != "" {
		return "", fmt.Errorf("the repository of %s is also the repository of %s, so it is not deleted with %s: take it out of this project's connector settings, then delete again", slug, others, slug)
	}
	out, _, err := a.runVerb(ctx, slug, "repo_delete", nil)
	if err != nil {
		return "", err
	}
	var d connector.RepoDeleted
	if err := json.Unmarshal(out, &d); err != nil {
		return "", err
	}
	if !d.Deleted {
		return d.Repo + " (already gone)", nil
	}
	return d.Repo, nil
}

// purgeMemory empties the namespace in hms, revokes its tokens (its token file goes) and deletes the vault entry of the tokens.
func (a *Admin) purgeMemory(ctx context.Context, ns string) (string, error) {
	if a.MemoryOff { // no memory service is connected to this instance: there is no namespace to empty
		return "no memory service is connected: nothing to remove", nil
	}
	if a.Memory == nil || a.Mem == nil || a.B.Vault == nil {
		return "", errors.New("memory is not configured on this broker")
	}
	path := "memory/" + ns
	said := "no memory namespace"
	tok, err := a.B.Vault.Read(ctx, a.Memory.Mount, path, string(memory.Admin))
	switch {
	case errors.Is(err, secrets.ErrNotFound):
	case err != nil:
		return "", fmt.Errorf("the admin token of %s cannot be read: %w", ns, err)
	default:
		if said, err = a.Mem.Call(ctx, tok, "purge", map[string]any{}); err != nil {
			return "", errors.New(strings.ReplaceAll(err.Error(), tok, "[redacted]"))
		}
	}
	// the vault entry before the file: while the entry is there, a retry still holds a token hms accepts
	if err := a.Memory.Writer.Destroy(ctx, a.Memory.Mount, path); err != nil {
		return "", err
	}
	if err := a.Memory.Remove(ns); err != nil {
		return "", err
	}
	return said + "; its tokens are revoked", nil
}

// purgeVault deletes every entry under projects/<slug>/ (the mount is flat: projects/<slug>/<name>, ops/openbao/PATHS.md).
func (a *Admin) purgeVault(ctx context.Context, slug string) ([]string, error) {
	if a.Writer == nil || a.B.Vault == nil {
		return nil, errors.New("this broker has no vault writer")
	}
	keys, err := a.Writer.List(ctx, "projects", slug)
	if err != nil {
		return nil, err
	}
	var gone []string
	for _, k := range keys {
		if strings.HasSuffix(k, "/") {
			return gone, fmt.Errorf("projects/%s/%s is a folder; the project's entries are flat, so nothing below it is deleted here", slug, k)
		}
		if err := a.Writer.Destroy(ctx, "projects", slug+"/"+k); err != nil {
			return gone, err
		}
		gone = append(gone, "projects/"+slug+"/"+k)
	}
	return gone, nil
}
