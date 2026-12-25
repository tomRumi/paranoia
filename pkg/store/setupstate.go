package store

import (
	"context"
	"fmt"
	"strings"
)

// SetupItem is one step of "Set up Paranoia": where it is done and whether the real state says it is.
type SetupItem struct {
	Key, Label, Why, Href string
	Done                  bool
	Counted               string // what the line counted, in words, from the same rows the page of the step lists
	Optional              bool   // not done and nothing asks for it: no project needs it yet, so the line reads Optional, never Not done, and does not hold the setup open
}

// SetupState reads, in the order an owner does them, what is set up, and says on each line what it counted (the names, from the rows the step's own page lists): a model provider that is on
// and whose last check was green, a code host whose last check was green, a skill source that was fetched (the box's own `local` is on the page like the others), a tool server whose last
// check was green, a credential the owner added (a provider's key and a code host's token were added on their own steps), a project people work in.
func SetupState(ctx context.Context, q DBTX) ([]SetupItem, error) {
	return SetupStateFor(ctx, q, SetupNeeds{})
}

// SetupNeeds is what the projects' own pages ask for (the one rule: the gaps a project page lists, pkg/wfbind GapsOf). A step nothing asks for is optional. No project page asks for a skill
// source or a credential of the owner's (a project's missing key is its own fix link), so those are always optional; a tool server is asked for only by a project whose steps call a slot no
// environment answer fills.
type SetupNeeds struct{ Tools bool }

// SetupStateFor is SetupState for the needs the projects' pages state.
func SetupStateFor(ctx context.Context, q DBTX, need SetupNeeds) ([]SetupItem, error) {
	var prov, provAll, host, hostAll, skills, skillsAll, tools, toolsAll, creds, credsAll []string
	var proj bool
	names := func(ok, all string) string { // the names that pass, and the names the page lists
		arr := func(sel string) string {
			return `coalesce((SELECT array_agg(n ORDER BY n) FROM (` + sel + `) x(n)), '{}')`
		}
		return arr(ok) + `, ` + arr(all)
	}
	err := q.QueryRow(ctx, `SELECT `+
		names(`SELECT name FROM ao.providers WHERE removed_at IS NULL AND enabled AND last_test_ok`, `SELECT name FROM ao.providers WHERE removed_at IS NULL`)+`, `+
		names(`SELECT name FROM ao.code_hosts WHERE removed_at IS NULL AND last_check_ok`, `SELECT name FROM ao.code_hosts WHERE removed_at IS NULL`)+`, `+
		names(`SELECT name FROM ao.skill_sources WHERE removed_at IS NULL AND last_fetch_ok`, `SELECT name FROM ao.skill_sources WHERE removed_at IS NULL`)+`, `+
		names(`SELECT name FROM ao.mcp_servers WHERE removed_at IS NULL AND last_check_ok`, `SELECT name FROM ao.mcp_servers WHERE removed_at IS NULL`)+`, `+
		names(ownCredentials(), ownCredentials())+`,
		EXISTS (SELECT 1 FROM ao.projects p WHERE `+ListedProjectSQL+`)`).Scan(&prov, &provAll, &host, &hostAll, &skills, &skillsAll, &tools, &toolsAll, &creds, &credsAll, &proj)
	if err != nil {
		return nil, err
	}
	creds, credsAll = ownerCredentialNames(creds), ownerCredentialNames(credsAll)
	say := func(ok, all []string, how, todo, none string) string { // how: what a counted one did ("fetched ok"); todo: what to do when the page lists some and none did
		switch {
		case len(ok) > 0:
			return fmt.Sprintf("Counted %d: %s (%s).", len(ok), someOf(ok), how)
		case len(all) > 0:
			return fmt.Sprintf("Counted none: the page lists %d (%s), none %s yet: open the page and %s.", len(all), someOf(all), how, todo)
		}
		return "Counted none. " + none
	}
	items := []SetupItem{
		{"provider", "Connect a model provider", "The agents think on a model: a Claude Max token or an OpenRouter key.", "/integrations/providers", len(prov) > 0, say(prov, provAll, "checked ok", "check one, or add your own", "No provider is added."), false},
		{"code-host", "Connect a code host", "Where the code lives: the bundled Forgejo, or GitHub.", "/integrations/code-hosts", len(host) > 0, say(host, hostAll, "checked ok", "check one, or add your own", "No code host is added."), false},
		{"skills", "Add a skill source", "Skills are the how-to texts agents read before they work.", "/integrations/skills", len(skills) > 0, say(skills, skillsAll, "fetched ok", "fetch one, or add your own", "No skill source is on the page."), false},
		{"tools", "Add a tool server", "The outside systems agents may call.", "/integrations/tools", len(tools) > 0, say(tools, toolsAll, "checked ok", "check one, or add your own", "No tool server is added."), false},
		{"credentials", "Add a credential", "Tokens and files agents need, kept in the vault; their values are never shown.", "/integrations/credentials", len(creds) > 0, say(creds, credsAll, "added by you", "add one", "A provider's key and a code host's token are not counted: they were added with their own step."), false},
		{"project", "Create your first project", "A project brings a workflow and its agents; cards run in it.", "/projects/new", proj, map[bool]string{true: "Counted 1: a project people work in.", false: "Counted none. No project is made yet."}[proj], false},
	}
	for i := range items {
		it := &items[i]
		switch it.Key {
		case "skills", "credentials":
			it.Optional = !it.Done
		case "tools":
			it.Optional = !it.Done && !need.Tools
		}
	}
	return items, nil
}

// ownCredentials is the SELECT of the credentials the owner added: the tool and file ones, not a provider's key, not a code host's token or webhook secret, which their own steps made.
func ownCredentials() string {
	return `SELECT r.name FROM ao.secret_refs r WHERE r.removed_at IS NULL AND r.session_chat IS NULL AND r.kind IN ('tool','file') AND NOT EXISTS (SELECT 1 FROM ao.code_hosts h WHERE h.token_ref_id=r.id OR h.webhook_ref_id=r.id)`
}

// SetupDone is true when every item is.
func SetupDone(items []SetupItem) bool {
	for _, i := range items {
		if !i.Done && !i.Optional {
			return false
		}
	}
	return true
}

// ListedProject is a project people work in, with the workflow it runs and that workflow's current version (0 when it has none).
type ListedProject struct {
	ID                int64
	Slug, Prefix      string
	WorkflowVersionID int64
	Workflow          string
}

// ListedProjects is the projects people work in (ListedProjectSQL), by slug.
func ListedProjects(ctx context.Context, q DBTX) ([]ListedProject, error) {
	rows, err := q.Query(ctx, `SELECT p.id, p.slug, p.prefix, coalesce(wf.current_version_id,0), wf.name FROM ao.projects p JOIN ao.workflows wf ON wf.id=p.workflow_id WHERE `+ListedProjectSQL+` ORDER BY p.slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ListedProject
	for rows.Next() {
		var p ListedProject
		if err := rows.Scan(&p.ID, &p.Slug, &p.Prefix, &p.WorkflowVersionID, &p.Workflow); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Paused is the Pause switch: true while no new container starts.
func Paused(ctx context.Context, q DBTX) bool {
	var paused bool
	q.QueryRow(ctx, `SELECT coalesce((SELECT value::text='true' FROM ao.settings WHERE key='paused'),false)`).Scan(&paused)
	return paused
}

// someOf names the first three of a list and counts the rest: the line says how many, not every internal id.
func someOf(names []string) string {
	if len(names) <= 3 {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:3], ", "), len(names)-3)
}

// credentialNames is the names an owner reads for the references of credentials' fields (credentials/<name>/<field>, projects/<slug>/<name>/<field>): the name, once per credential, never the
// vault's path.
func ownerCredentialNames(refs []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, ref := range refs {
		n, parts := ref, strings.Split(ref, "/")
		switch {
		case len(parts) == 3 && parts[0] == "credentials":
			n = parts[1]
		case len(parts) == 4 && parts[0] == "projects":
			n = parts[2]
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// FirstOpen is the key of the step to do next: the first that is not done and not optional, else the first that is not done; "" when every step is done.
func FirstOpen(items []SetupItem) string {
	first := ""
	for _, it := range items {
		switch {
		case it.Done:
		case !it.Optional:
			return it.Key
		case first == "":
			first = it.Key
		}
	}
	return first
}
