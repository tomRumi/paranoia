package seed

import "fmt"

// codeHosts adds the code hosts of code-hosts/<name>.json (migration 0730), after the secret refs: a host names its bot token and its webhook secret by name. A host already
// there (the installer's bundled Forgejo, an earlier import) is left as it is.
func (im *importer) codeHosts() error {
	for _, name := range sorted(im.c.CodeHosts) {
		h := im.c.CodeHosts[name]
		if removed(im.ctx, im.tx, "code_hosts", name) {
			continue
		}
		token, err := im.ref("secret_refs", "name", h.Token)
		if err != nil {
			return fmt.Errorf("code host %s: its token: %w", name, err)
		}
		hook, err := im.ref("secret_refs", "name", h.WebhookSecret)
		if err != nil {
			return fmt.Errorf("code host %s: its webhook secret: %w", name, err)
		}
		if _, err := im.insert("code host "+name, `INSERT INTO ao.code_hosts(name,module,web_url,api_url,bundled,host_config,token_ref_id,webhook_ref_id,written_by)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING RETURNING id`,
			name, h.Module, h.WebURL, h.APIURL, h.Bundled, obj(h.HostConfig), token, hook, im.by); err != nil {
			return fmt.Errorf("code host %s: %w", name, err)
		}
	}
	return nil
}

// projectHosts puts each project this import made on the code host and repository its settings.json names (after the projects and the hosts exist). A project configured by
// hand names neither and keeps its connector_config alone.
func (im *importer) projectHosts() error {
	for _, slug := range sorted(im.newProject) {
		p := im.c.Projects[slug].Settings
		if p.CodeHost == nil {
			continue
		}
		host, err := im.ref("code_hosts", "name", p.CodeHost)
		if err != nil {
			return fmt.Errorf("project %s: %w", slug, err)
		}
		if _, err := im.tx.Exec(im.ctx, `UPDATE ao.projects SET code_host_id=$2, repo=$3 WHERE id=$1`, im.newProject[slug], *host, *p.Repo); err != nil {
			return fmt.Errorf("project %s: its code host %s: %w", slug, *p.CodeHost, err)
		}
	}
	return nil
}
