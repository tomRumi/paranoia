package seed

import "fmt"

// skillSources adds the git skill sources of skill-sources.json (migration 0729), after the secret refs: a source names its credential by name. The local source is the
// migration's own row; a source already there is left.
func (im *importer) skillSources() error {
	for _, s := range im.c.Sources {
		if removed(im.ctx, im.tx, "skill_sources", s.Name) {
			continue
		}
		if s.Name == "local" { // the migration's own row: only its switch is configuration
			if _, err := im.tx.Exec(im.ctx, `UPDATE ao.skill_sources SET all_skills=$1 WHERE name='local' AND kind='local'`, s.AllSkills); err != nil {
				return fmt.Errorf("skill source local: %w", err)
			}
			continue
		}
		cred, err := im.ref("secret_refs", "name", s.Credential)
		if err != nil {
			return fmt.Errorf("skill source %s: %w", s.Name, err)
		}
		if _, err := im.insert("skill source "+s.Name, `INSERT INTO ao.skill_sources(name,kind,url,ref,credential_id,all_skills,written_by) VALUES ($1,'git',$2,$3,$4,$5,$6) ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING RETURNING id`,
			s.Name, s.URL, s.Ref, cred, s.AllSkills, im.by); err != nil {
			return fmt.Errorf("skill source %s: %w", s.Name, err)
		}
	}
	return nil
}
