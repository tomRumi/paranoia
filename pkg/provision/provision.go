// Package provision makes a project (and, at seed time, an agent and the shared space) complete: its memory namespace with tokens (the secret_refs rows the three memory servers'
// templated credentials name, migration 0101), and its place in the vault with the listing of the keys it is expected to hold (backlog "MVP addition: project provisioning", M4.6). Every step can be repeated: a creation that was
// interrupted is finished by running it again, and a complete project is left as it is. A step that fails is written down with its words (project_provision), shown on the project's page, and
// retried by the same call. The project's archive and delete, the inverse of making it, are in lifecycle.go.
package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/mcpreg"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/wfbind"
)

// Admin is what provisioning asks of the broker (broker.AdminClient implements it).
type Admin interface {
	MemoryEnsure(ctx context.Context, ns, scope string) error
	SecretExists(ctx context.Context, bao string) (bool, error)
	WriteSecret(ctx context.Context, name, value string) error
}

// P provisions into one database through one broker.
type P struct {
	DB    *pgxpool.Pool
	Admin Admin
	Mount string // the vault mount of this product, "agent_orchestrator"
}

// recallHow is how hms's recall answers (internal/server/server.go recall: QuotaWiki 2, QuotaMemory 1; layer "memory" up to 5), said once so a run does not mistake one note for all there is.
const recallHow = "A plain recall returns up to two curated pages and the one best note; recall with layer:\"memory\" returns up to five notes. The project is the one your token holds: leave `project` out."

// Mount is one memory server as its mcp_servers row holds it (migration 0101): the name a run sees (mcp__project_memory__recall ...), the templated credential, the tools a run is shown and
// the one line ready.md shows. Each namespace is one hms project of the same name, and the token decides which one a call reaches. The tools are never verify, list_memory, stats, wiki_read,
// fact_add or feedback: those are the owner's. Every one is class `read` (the tools of a memory mount change no outside system, and `learn` lands unverified: design 9.2 "learn in ro: allowed").
type Mount struct {
	Name, Path, Field string
	Tools             []string
	Note              string
}

// Mounts are the three memory servers on a vault mount. A project's token is the run's agent's own staged one (D2); an agent's notebook token and the shared read token are fixed fields.
func Mounts(vaultMount string) []Mount {
	at := func(ns string) string { return memory.SecretPath(vaultMount, ns) }
	return []Mount{
		{"project_memory", at("ao-p-{project}"), memory.RunField("{agent}"), []string{"recall", "learn"},
			"project_memory: this project's notes, shared by every run of the project. recall before you decide. " + recallHow + " learn what you found about the target as `<entity>: <fact>` with its source and date; it lands unverified, marked with your name, until the owner or the deputy-owner verifies it. To replace a note of yours that is still unverified, learn the new text with supersedes set to its id."},
		{"agent_memory", at("ao-a-{agent}"), string(memory.Agent), []string{"recall", "learn", "retire"},
			"agent_memory: your own notebook, kept between your runs; nobody reviews it, so what you learn counts at once. " + recallHow + " learn what your next run should know; supersede or retire a note of yours that proved wrong."},
		{"shared_memory", at(memory.Shared), string(memory.Read), []string{"recall"},
			"shared_memory: facts about the factory itself that the owner keeps. recall only; you cannot add to it. " + recallHow},
	}
}

// Servers registers the three memory servers (rows of mcp_servers, shown in Setup) through pkg/mcpreg, the one registration every MCP server goes through, and the class of each tool a run is
// shown. url is hms's MCP address on this box. The seed replaces a row it wrote itself; a row the owner saved in Setup or with `ao mcp add` is left as the owner has it (M7.0 additions).
func (p *P) Servers(ctx context.Context, url string) error {
	var sys int64
	if err := p.DB.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system' LIMIT 1`).Scan(&sys); err != nil {
		return err
	}
	for _, m := range Mounts(p.Mount) {
		if _, err := mcpreg.Seed(ctx, p.DB, sys, mcpreg.Server{Name: m.Name, URL: url, Tools: m.Tools, CredPath: m.Path, CredField: m.Field, ToolClass: "read",
			AllRuns: true, Keeps: true, Note: m.Note, ROStrategy: "no_writes", RequireTools: []string{"recall"}}); err != nil {
			return err
		}
	}
	return nil
}

// Agents are the agents that work in every project: each has its own token in each project's memory (D2). An archived agent gets none in a namespace made after it was archived.
func (p *P) Agents(ctx context.Context) ([]string, error) {
	rows, err := p.DB.Query(ctx, `SELECT name FROM ao.agents WHERE archived_at IS NULL ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// refs makes the secret_refs rows of a namespace's tokens: one row per vault field (memory.TokensOf), so Setup lists each token, the memory servers' templated credentials find the one a run
// is to present, and the broker mints exactly these. A project's run tokens are one per agent (row memory/<ns>/run.<agent>). It returns the names of the rows it inserted, also with an error.
func (p *P) refs(ctx context.Context, scope, ns, name string) (made []string, err error) {
	var who []string
	switch scope {
	case "project":
		if who, err = p.Agents(ctx); err != nil {
			return nil, err
		}
	case "agent":
		who = []string{name}
	}
	for _, tk := range memory.TokensOf(scope, who...) {
		var row string
		err := p.DB.QueryRow(ctx, `INSERT INTO ao.secret_refs(name,bao_path,bao_field) VALUES ($1,$2,$3) ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING RETURNING name`, "memory/"+ns+"/"+tk.Field, memory.SecretPath(p.Mount, ns), tk.Field).Scan(&row)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return made, err
		}
		made = append(made, row)
	}
	return made, nil
}

// making lets one pass at a time make tokens in this process: a pass that fails takes its rows back, and no other pass may have counted on them in between (it would write the token file without them).
var making = make(chan struct{}, 1)

// tokens writes a namespace's rows and has the broker mint their tokens. A row means a token was made: what this call inserted is removed again when it fails.
func (p *P) tokens(ctx context.Context, scope, ns, name string) error {
	select {
	case making <- struct{}{}:
		defer func() { <-making }()
	case <-ctx.Done():
		return ctx.Err()
	}
	made, err := p.refs(ctx, scope, ns, name)
	if err == nil {
		err = p.Admin.MemoryEnsure(ctx, ns, scope)
	}
	if err != nil && len(made) > 0 {
		undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second) // the failure may be the caller's time running out
		defer cancel()
		if _, derr := p.DB.Exec(undo, `DELETE FROM ao.secret_refs WHERE removed_at IS NULL AND name = ANY($1)`, made); derr != nil {
			err = errors.Join(err, derr)
		}
	}
	return err
}

// Namespace makes one namespace complete: the secret_refs rows of its tokens, then the tokens through the broker. scope is project, agent or shared; name is the project's slug, the agent's
// name, or the shared space's. A new agent also gets its token in every project (D2), so its first run can write.
func (p *P) Namespace(ctx context.Context, scope string, ns, name string) error {
	if err := p.tokens(ctx, scope, ns, name); err != nil {
		return err
	}
	if scope != "agent" {
		return nil
	}
	rows, err := p.DB.Query(ctx, `SELECT p.slug FROM ao.projects p WHERE p.archived_at IS NULL AND EXISTS (SELECT 1 FROM ao.secret_refs r WHERE r.removed_at IS NULL AND r.name='memory/ao-p-'||p.slug||'/admin') ORDER BY p.slug`) // the projects that have memory; an archived one (or one being deleted) gets no new tokens
	if err != nil {
		return err
	}
	var slugs []string
	for rows.Next() {
		var slug string
		rows.Scan(&slug)
		slugs = append(slugs, slug)
	}
	rows.Close()
	var failed []string
	for _, slug := range slugs {
		ns, err := memory.ProjectNS(slug)
		if err == nil {
			err = p.Namespace(ctx, "project", ns, slug)
		}
		if err != nil {
			failed = append(failed, slug+": "+err.Error())
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("the agent %s has no token yet in: %s", name, strings.Join(failed, "; "))
	}
	return nil
}

// Project runs every step for the project and records each one. It returns the steps that failed, in words; an empty list means the project is complete.
func (p *P) Project(ctx context.Context, slug string) []string {
	var id int64
	var kind string
	var archived bool
	if err := p.DB.QueryRow(ctx, `SELECT id, kind, archived_at IS NOT NULL FROM ao.projects WHERE slug=$1`, slug).Scan(&id, &kind, &archived); err != nil {
		return []string{"the project " + slug + " does not exist"}
	}
	if archived { // a delete archives first, so this also covers a half-deleted project: its vault entry and memory are not made again behind the delete
		return []string{"the project " + slug + " is archived or being deleted, so nothing is provisioned for it; unarchive it first"}
	}
	type step struct {
		name string
		do   func() error
	}
	steps := []step{{"vault", func() error { return p.vaultSpace(ctx, slug, kind) }}}
	// the memory step only where a memory service is connected: its server rows exist (`ao memory seed` makes them, and makes every project's namespace then). Paranoia works
	// without one (owner, 2026-12-17), and the same row is what turns memory on for a run (pkg/ready).
	if slices.Contains(store.ProjectSteps(ctx, p.DB), "memory") {
		steps = append([]step{{"memory", func() error {
			ns, err := memory.ProjectNS(slug)
			if err != nil {
				return err
			}
			return p.Namespace(ctx, "project", ns, slug)
		}}}, steps...)
	}
	var failed []string
	for _, st := range steps {
		err := st.do()
		status, detail := "ok", ""
		if err != nil {
			status, detail = "failed", err.Error()
			failed = append(failed, st.name+": "+detail)
		}
		p.DB.Exec(ctx, `INSERT INTO ao.project_provision(project_id, step, status, detail) VALUES ($1,$2,$3,$4)
			ON CONFLICT (project_id, step) DO UPDATE SET status=EXCLUDED.status, detail=EXCLUDED.detail, at=now()`, id, st.name, status, detail)
		p.DB.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, project_id, summary) VALUES ((SELECT id FROM ao.actors WHERE name='system' LIMIT 1),'config','project.provision',$1,$2)`,
			id, fmt.Sprintf("provisioning %s: step %s %s%s", slug, st.name, status, map[bool]string{true: ": " + detail}[detail != ""]))
	}
	return failed
}

// vaultSpace prepares the project's place in the vault: the entry projects/<slug>/expected-keys lists the keys the project is expected to hold (from the setting expected_keys, a map of kind to
// names, edited in Settings; empty for a kind it does not name). Secrets are flat under projects/<slug>/ (ops/openbao/PATHS.md); the listing holds names, never a value.
func (p *P) vaultSpace(ctx context.Context, slug, kind string) error {
	name, bao := "projects/"+slug+"/expected-keys", "projects/"+slug+"/expected-keys"
	if _, err := p.DB.Exec(ctx, `INSERT INTO ao.secret_refs(name,bao_path,bao_field) VALUES ($1,$2,'keys') ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING`, name, bao); err != nil {
		return err
	}
	if ok, err := p.Admin.SecretExists(ctx, bao); err != nil {
		return err
	} else if ok {
		return nil
	}
	var raw []byte
	p.DB.QueryRow(ctx, `SELECT value FROM ao.settings WHERE key='expected_keys'`).Scan(&raw)
	byKind := map[string][]string{}
	json.Unmarshal(raw, &byKind)
	keys := byKind[kind]
	if keys == nil {
		keys = []string{}
	}
	list, _ := json.Marshal(keys)
	return p.Admin.WriteSecret(ctx, name, string(list))
}

var slugRe = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
var prefixRe = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,5}$`)

// New is the input of the New project dialog.
type New struct{ Slug, Prefix, Workflow, Kind string }

// Ensure is `ao provision`: Create for a slug nobody has, and for a project that exists (an interrupted creation, a lost token file) the retry, Project, which finishes whatever step is
// missing and changes nothing when all are done. An archived or half-deleted project is refused by Project. Create alone, the dialog's, refuses a slug that is taken.
func (p *P) Ensure(ctx context.Context, in New, actor int64) (failed []string, err error) {
	var exists bool
	if err := p.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.projects WHERE slug=$1)`, strings.TrimSpace(in.Slug)).Scan(&exists); err != nil {
		return nil, err
	}
	if exists {
		return p.Project(ctx, strings.TrimSpace(in.Slug)), nil
	}
	return p.Create(ctx, in, actor)
}

// Create makes the project row and provisions it. A name or a slug that cannot be used (one taken, an archived project's too) is refused in words before anything is written. The returned failures are the steps to retry.
func (p *P) Create(ctx context.Context, in New, actor int64) (failed []string, err error) {
	in.Slug, in.Prefix, in.Kind = strings.TrimSpace(in.Slug), strings.ToUpper(strings.TrimSpace(in.Prefix)), strings.TrimSpace(in.Kind)
	switch {
	case !slugRe.MatchString(in.Slug) || len(in.Slug) > 30:
		return nil, fmt.Errorf("the slug %q must be lower case letters, digits and single hyphens, at most 30 characters", in.Slug)
	case !prefixRe.MatchString(in.Prefix):
		return nil, fmt.Errorf("the card prefix %q must be 2 to 6 capital letters or digits, starting with a letter", in.Prefix)
	case in.Kind == "":
		return nil, fmt.Errorf("the kind is required")
	}
	if _, err := memory.ProjectNS(in.Slug); err != nil {
		return nil, err
	}
	var wf int64
	if p.DB.QueryRow(ctx, `SELECT id FROM ao.workflows WHERE slug=$1 AND kind='template'`, in.Workflow).Scan(&wf) != nil { // a project starts from a template (design fn-projenv 11)
		return nil, fmt.Errorf("there is no workflow template %q", in.Workflow)
	}
	// the project's env starts as a copy of the template (design fn-projenv 2); it binds when the template's image has a digest
	var tpl int64
	var hasEnv bool
	if p.DB.QueryRow(ctx, `SELECT e.id, coalesce(ev.image_digest,'')<>'' FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id WHERE e.kind='template'`).Scan(&tpl, &hasEnv) != nil {
		return nil, fmt.Errorf("there is no template environment with a saved version, so a new project has nothing to start from; save one under Setup, Environments")
	}
	// binding (design 4.2): a project that cannot run its workflow yet (a server slot, a connector, a restore point it lacks) is made INACTIVE, so no card is placed into a stall;
	// the project page says what is missing, and the settings save turns it on only once it can run (pkg/wfbind). The same "not complete yet" rule as the steps below.
	active, why := true, ""
	if g, gerr := wfbind.Current(ctx, p.DB, in.Workflow); gerr != nil {
		return nil, gerr
	} else if g == nil { // no saved version: nothing to run yet (the same words as wfbind.Status)
		active, why = false, "the workflow "+in.Workflow+" has no saved version yet"
	} else if f, ferr := wfbind.ForNew(ctx, p.DB, g, in.Slug, hasEnv); ferr != nil {
		return nil, ferr
	} else if len(f) > 0 {
		active = false
		for i, x := range f { // every reason, so the proof's own sentence is not hidden behind another finding
			if i > 0 {
				why += "; "
			}
			why += x.Text
		}
	}
	tx, err := p.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var pid int64
	err = tx.QueryRow(ctx, `INSERT INTO ao.projects(slug,prefix,kind,workflow_id,active) VALUES ($1,$2,$3,$4,$5) ON CONFLICT (slug) DO NOTHING RETURNING id`, in.Slug, in.Prefix, in.Kind, wf, active).Scan(&pid)
	if err == pgx.ErrNoRows { // the slug is taken (by a live, an archived or a half-deleted project): said in words, never "created"; Project is the retry of a project that exists
		return nil, fmt.Errorf("a project with the slug %s exists already (an archived one too): pick another slug, or open that project", in.Slug)
	}
	if err != nil {
		return nil, fmt.Errorf("the project was not created (is the prefix %s taken?): %w", in.Prefix, err)
	}
	// made now: its env and its workflow in the same transaction, so no project exists without them (design fn-projenv 2, 11)
	if _, err := store.GiveProjectEnv(ctx, tx, pid, tpl, actor); err != nil {
		return nil, err
	}
	if _, err := store.GiveProjectWorkflow(ctx, tx, pid, in.Workflow, actor); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	p.DB.Exec(ctx, `INSERT INTO ao.history(actor_id, kind, action, project_id, summary) VALUES ($1,'config','project.created',$2,$3)`, actor, pid, "project "+in.Slug+" created ("+in.Kind+", "+in.Workflow+")"+map[bool]string{true: "", false: ", inactive until it can run the workflow: " + why}[active])
	return p.Project(ctx, in.Slug), nil
}
