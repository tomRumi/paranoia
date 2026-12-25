package provision

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/pkg/wfbind"
)

// Lack is one memory token that is not there: the agent's own notebook (Project ""), or the agent's token in a project.
type Lack struct{ Agent, Project string }

// saveWait is how long a save waits for the tokens: the save is done by then, and what is still missing is said on the pages.
const saveWait = 20 * time.Second

func (p *P) memoryOn(ctx context.Context) bool {
	return slices.Contains(store.ProjectSteps(ctx, p.DB), "memory")
}

// Missing are the memory tokens that live agents lack: their notebooks and their tokens in every live project. None where no memory service is connected. A notebook an agent's name does not
// allow (NoNotebook) is not listed: nothing can make it.
func (p *P) Missing(ctx context.Context) ([]Lack, error) {
	if !p.memoryOn(ctx) {
		return nil, nil
	}
	rows, err := p.DB.Query(ctx, `SELECT a.name, coalesce(p.slug,'') FROM ao.agents a
		CROSS JOIN (SELECT NULL::text AS slug UNION ALL SELECT slug FROM ao.projects WHERE archived_at IS NULL) p
		WHERE a.archived_at IS NULL AND NOT EXISTS (SELECT 1 FROM ao.secret_refs r WHERE r.removed_at IS NULL
			AND r.name = CASE WHEN p.slug IS NULL THEN 'memory/ao-a-'||a.name||'/agent' ELSE 'memory/ao-p-'||p.slug||'/run.'||a.name END)
		ORDER BY 2, 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Lack
	for rows.Next() {
		var l Lack
		if err := rows.Scan(&l.Agent, &l.Project); err != nil {
			return nil, err
		}
		if l.Project == "" && NoNotebook(l.Agent) {
			continue
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// NoNotebook says the agent's name is too long for a memory namespace of its own (names made before the limit).
func NoNotebook(agent string) bool {
	_, err := memory.AgentNS(agent)
	return err != nil
}

// Complete makes every token Missing lists. Tokens that exist are not changed.
func (p *P) Complete(ctx context.Context) error {
	lacks, err := p.Missing(ctx)
	if err != nil {
		return err
	}
	var errs []error
	done := map[string]bool{}
	for _, l := range lacks {
		scope, name, ns := "project", l.Project, ""
		if l.Project == "" {
			scope, name = "agent", l.Agent
			ns, err = memory.AgentNS(name)
		} else {
			ns, err = memory.ProjectNS(name)
		}
		if done[ns] {
			continue
		}
		done[ns] = true
		if err == nil {
			err = p.tokens(ctx, scope, ns, name)
		}
		if err != nil {
			errs = append(errs, errors.New(ns+": "+err.Error()))
		} else if scope == "project" { // a memory step that failed earlier is done now
			if _, err := p.DB.Exec(ctx, `UPDATE ao.project_provision SET status='ok', detail='', at=now() WHERE step='memory' AND status<>'ok' AND project_id=(SELECT id FROM ao.projects WHERE slug=$1)`, name); err != nil {
				errs = append(errs, err)
			}
		}
		if ctx.Err() != nil {
			break
		}
	}
	return errors.Join(errs...)
}

// AfterSave is Complete after an agent or a workflow was saved: the save stands whatever happens here, also when the caller has gone, and what is still missing is said on the pages.
func (p *P) AfterSave(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveWait)
	defer cancel()
	if err := p.Complete(ctx); err != nil {
		slog.Warn("memory tokens are still missing", "error", err)
	}
}

// CheckName refuses a new agent's name that could never have a notebook, where a memory service is connected.
func (p *P) CheckName(ctx context.Context, name string) error {
	if p.memoryOn(ctx) && NoNotebook(name) {
		return contract.Refuse(422, "With a memory service connected the agent's name is at most %d characters, so that it can have its own notebook; this one has %d.", MaxNotebookName, utf8.RuneCountInString(name))
	}
	return nil
}

// MaxNotebookName is the longest agent name a notebook's namespace (ao-a-<agent>, at most 40) takes.
const MaxNotebookName = 35

// NameLimit is the longest name a new agent may have here.
func (p *P) NameLimit(ctx context.Context, otherwise int) int {
	if p.memoryOn(ctx) {
		return MaxNotebookName
	}
	return otherwise
}

// Fix is what to say about tokens a project or an agent lacks: the words, and whether pressing a button can make them.
type Fix struct {
	Text, Href string
	Button     bool
}

// ProjectLacks is what the agents of the project's workflow lack to run there (their token in the project, their notebook).
func (p *P) ProjectLacks(ctx context.Context, slug string) ([]Fix, error) {
	if !p.memoryOn(ctx) {
		return nil, nil
	}
	named, err := wfbind.OfProject(ctx, p.DB, slug)
	if err != nil {
		return nil, err
	}
	lacks, err := p.Missing(ctx)
	if err != nil {
		return nil, err
	}
	var lack, long []string
	for _, a := range named {
		if slices.ContainsFunc(lacks, func(l Lack) bool { return l.Agent == a.Agent && (l.Project == "" || l.Project == slug) }) {
			lack = append(lack, a.Agent)
		}
		if NoNotebook(a.Agent) {
			long = append(long, a.Agent)
		}
	}
	var out []Fix
	if len(lack) > 0 {
		out = append(out, Fix{Text: "A memory token is missing for " + strings.Join(lack, ", ") + ": press Make memory tokens on the project's page.", Href: "/projects/" + slug + "#memory-tokens", Button: true})
	}
	for _, a := range long {
		out = append(out, Fix{Text: NoNotebookText(a), Href: "/agents/" + a + "/config"})
	}
	return out, nil
}

// AgentLacks is what one agent lacks, for its own page.
func (p *P) AgentLacks(ctx context.Context, agent string) ([]Fix, error) {
	if !p.memoryOn(ctx) {
		return nil, nil
	}
	lacks, err := p.Missing(ctx)
	if err != nil {
		return nil, err
	}
	var where []string
	for _, l := range lacks {
		switch {
		case l.Agent != agent:
		case l.Project == "":
			where = append(where, "its own notebook")
		default:
			where = append(where, "project "+l.Project)
		}
	}
	var out []Fix
	if len(where) > 0 {
		out = append(out, Fix{Text: "A memory token is missing for " + agent + ": " + strings.Join(where, ", ") + ".", Button: true})
	}
	if NoNotebook(agent) {
		out = append(out, Fix{Text: NoNotebookText(agent)})
	}
	return out, nil
}

// NoNotebookText is why an agent with a too long name has no notebook, and what to do.
func NoNotebookText(agent string) string {
	return "The agent " + agent + " cannot have its own notebook: its name is longer than " + strconv.Itoa(MaxNotebookName) + " characters. Make a copy under a shorter name (New agent, copy of it) and put the copy into the workflow."
}
