package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/domain/integrations"
)

// skillSourceRepo is ao.skill_sources (migration 0729): the git repositories skills come from.
type skillSourceRepo repos

const skillSourceCols = `SELECT id, name, kind, url, ref, credential_id, head, last_fetch_at, coalesce(last_fetch_ok,false), last_fetch_text, last_fetch_class, last_fetch_detail, all_skills FROM ao.skill_sources`

type skillSourceRow struct {
	s   integrations.SkillSource
	ref *int64
}

func scanSkillSource(row pgx.Row) (skillSourceRow, error) {
	var x skillSourceRow
	var at *time.Time
	if err := row.Scan(&x.s.ID, &x.s.Name, &x.s.Kind, &x.s.URL, &x.s.Ref, &x.ref, &x.s.Head, &at, &x.s.LastFetch.OK, &x.s.LastFetch.Text, &x.s.LastFetch.Class, &x.s.LastFetch.Detail, &x.s.AllSkills); err != nil {
		return x, err
	}
	if at != nil {
		x.s.LastFetch.At = *at
	}
	return x, nil
}

// withCredential reads the source's credential row (no value), after the source's own query is closed: one connection runs one query at a time inside a transaction.
func (k skillSourceRepo) withCredential(ctx context.Context, x skillSourceRow) (integrations.SkillSource, error) {
	if x.ref != nil {
		c, err := credentialRepo(k).named(ctx, *x.ref)
		if err != nil {
			return x.s, err
		}
		x.s.Credential = &c
	}
	return x.s, nil
}

// List is every source, local first, then by name.
func (k skillSourceRepo) List(ctx context.Context) ([]integrations.SkillSource, error) {
	rows, err := k.q.Query(ctx, skillSourceCols+` WHERE removed_at IS NULL ORDER BY kind <> 'local', name`)
	if err != nil {
		return nil, err
	}
	var xs []skillSourceRow
	for rows.Next() {
		x, err := scanSkillSource(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		xs = append(xs, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]integrations.SkillSource, 0, len(xs))
	for _, x := range xs {
		s, err := k.withCredential(ctx, x)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// Get is one source by name.
func (k skillSourceRepo) Get(ctx context.Context, name string) (integrations.SkillSource, error) {
	x, err := scanSkillSource(k.q.QueryRow(ctx, skillSourceCols+` WHERE removed_at IS NULL AND name=$1`, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return x.s, contract.Refuse(404, "There is no skill source %q.", name)
	}
	if err != nil {
		return x.s, err
	}
	return k.withCredential(ctx, x)
}

// Add inserts a git source.
func (k skillSourceRepo) Add(ctx context.Context, by int64, s integrations.SkillSource) (integrations.SkillSource, error) {
	w, err := repos(k).writer()
	if err != nil {
		return s, err
	}
	var cred *int64
	if s.Credential != nil {
		cred = &s.Credential.ID
	}
	err = w.QueryRow(ctx, `INSERT INTO ao.skill_sources(name, kind, url, ref, credential_id, written_by) VALUES ($1,'git',$2,$3,$4,$5) RETURNING id`, s.Name, s.URL, s.Ref, cred, by).Scan(&s.ID)
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code {
		case "23505":
			return s, contract.Refuse(422, "A skill source named %s already exists; pick another name.", s.Name)
		case "23503":
			if pe.ConstraintName == "skill_sources_credential_id_fkey" {
				return s, contract.Refuse(422, "The credential picked for %s does not exist (any more); pick another.", s.Name)
			}
		}
	}
	if err != nil {
		return s, err
	}
	s.Kind, s.Head, s.LastFetch = integrations.SkillSourceGit, "", integrations.Check{}
	return s, nil
}

// RecordFetch keeps the last fetch; head "" leaves the head.
func (k skillSourceRepo) RecordFetch(ctx context.Context, id int64, head string, c integrations.Check) error {
	w, err := repos(k).writer()
	if err != nil {
		return err
	}
	tag, err := w.Exec(ctx, `UPDATE ao.skill_sources SET head=CASE WHEN $2='' THEN head ELSE $2 END, last_fetch_at=$3, last_fetch_ok=$4, last_fetch_text=$5, last_fetch_class=$6, last_fetch_detail=$7 WHERE id=$1`, id, head, c.At, c.OK, c.Text, string(c.Class), c.Detail)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return contract.Refuse(404, "There is no such skill source.")
	}
	return nil
}

// Listers reads the lists that name the source's skills: each agent's current version, and each project. A local skill is named by its bare name or as local/<skill>.
func (k skillSourceRepo) Listers(ctx context.Context, source string) (map[string][]integrations.Use, error) {
	rows, err := k.q.Query(ctx, `SELECT x.skill, x.kind, x.name FROM (
		SELECT s AS skill_name, CASE WHEN a.archived_at IS NULL THEN 'agent' ELSE 'archived_agent' END AS kind, a.name FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id, unnest(av.skills) s
		UNION SELECT s, 'project', p.slug FROM ao.projects p JOIN ao.envs e ON e.project_id=p.id JOIN ao.env_versions ev ON ev.id=e.current_version_id, unnest(ev.skills) s
	) l CROSS JOIN LATERAL (SELECT CASE WHEN position('/' IN l.skill_name) = 0 THEN 'local' ELSE split_part(l.skill_name,'/',1) END AS src,
		CASE WHEN position('/' IN l.skill_name) = 0 THEN l.skill_name ELSE substr(l.skill_name, position('/' IN l.skill_name)+1) END AS skill, l.kind, l.name) x
	WHERE x.src=$1 ORDER BY x.skill, x.kind, x.name`, source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]integrations.Use{}
	for rows.Next() {
		var skill, kind, name string
		if err := rows.Scan(&skill, &kind, &name); err != nil {
			return nil, err
		}
		out[skill] = append(out[skill], listerUse(kind, name))
	}
	return out, rows.Err()
}

// listerUse is who lists a skill, with the page that shows the list.
func listerUse(kind, name string) integrations.Use {
	switch kind {
	case "agent":
		return integrations.Use{Kind: integrations.UseAgent, Name: name, Href: "/agents/" + name + "/config"}
	case "archived_agent":
		return integrations.Use{Kind: integrations.UseArchivedAgent, Name: name, Href: "/agents/" + name + "/config"}
	}
	return integrations.Use{Kind: integrations.UseProject, Name: name, Project: name, Href: "/projects/" + name + "/settings"}
}

// Remove is the tombstone of the source (removed_at).
func (k skillSourceRepo) Remove(ctx context.Context, id int64) error {
	w, err := repos(k).writer()
	if err != nil {
		return err
	}
	var kind string
	if err := w.QueryRow(ctx, `SELECT kind FROM ao.skill_sources WHERE id=$1`, id).Scan(&kind); errors.Is(err, pgx.ErrNoRows) {
		return contract.Refuse(404, "There is no such skill source.")
	} else if err != nil {
		return err
	}
	if kind == integrations.SkillSourceLocal {
		return contract.Refuse(409, "The local source is this box's own skills (skills.git) and cannot be removed.")
	}
	_, err = w.Exec(ctx, `UPDATE ao.skill_sources SET removed_at=now() WHERE id=$1 AND removed_at IS NULL`, id)
	return err
}

// SetCredential names the credential row that signs in to the source (nil: none).
func (k skillSourceRepo) SetCredential(ctx context.Context, id int64, credID *int64) error {
	w, err := repos(k).writer()
	if err != nil {
		return err
	}
	tag, err := w.Exec(ctx, `UPDATE ao.skill_sources SET credential_id=$2 WHERE id=$1 AND removed_at IS NULL`, id, credID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return contract.Refuse(404, "There is no such skill source.")
	}
	return nil
}

// SetAllSkills turns the source's "every run gets all its skills" switch on or off.
func (k skillSourceRepo) SetAllSkills(ctx context.Context, id int64, on bool) error {
	w, err := repos(k).writer()
	if err != nil {
		return err
	}
	tag, err := w.Exec(ctx, `UPDATE ao.skill_sources SET all_skills=$2 WHERE id=$1 AND removed_at IS NULL`, id, on)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return contract.Refuse(404, "There is no such skill source.")
	}
	return nil
}
