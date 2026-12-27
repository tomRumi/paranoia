package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/jackc/pgx/v5/pgxpool"

	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/store"
)

// skillsCmd: `ao skills seed` puts the shared skills (seed/shared/skills/<name>/) and every project's own (<seed-dir>/projects/<slug>/skills/<name>/; the product seed ships none) on the main branch of skills.git, then makes the
// lists the GUI shows: each agent's Config lists the skills of its role (seed/shared/skills/roles.json) and each project lists the skills of its own folder. A list is only set where it is empty,
// as a new agent version like any Config save, so a list the owner has edited is never put back; a skill the product adds for a role (added.json) is added to it once. Neither gives a skill
// whose name a list already takes from another source (offer). Safe to run again.
func skillsCmd(ctx context.Context, args []string) int {
	if len(args) < 1 || args[0] != "seed" {
		fmt.Fprintln(os.Stderr, "usage: ao skills seed [--seed-dir seed]   (AO_DSN, AO_SKILLS_DIR, AO_SKILLS_SCRIPT)")
		return 2
	}
	fs := flag.NewFlagSet("skills seed", flag.ContinueOnError)
	dir := fs.String("seed-dir", "seed", "the seed directory")
	if fs.Parse(args[1:]) != nil {
		return 2
	}
	st := skillStore()
	if st == nil {
		fmt.Fprintln(os.Stderr, "skills seed: AO_SKILLS_DIR is not set")
		return 1
	}
	srcs := []string{filepath.Join(*dir, "shared", "skills")}
	proj, _ := filepath.Glob(filepath.Join(*dir, "projects", "*", "skills"))
	srcs = append(srcs, proj...)
	head, err := st.Seed(ctx, srcs...)
	if err != nil {
		fmt.Fprintln(os.Stderr, "skills seed:", err)
		return 1
	}
	fmt.Println("skills.git main is at", head)
	db, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "skills seed:", err)
		return 1
	}
	defer db.Close()
	var roles map[string][]string
	if b, err := os.ReadFile(filepath.Join(*dir, "shared", "skills", "roles.json")); err == nil {
		if err := json.Unmarshal(b, &roles); err != nil {
			fmt.Fprintln(os.Stderr, "skills seed: roles.json:", err)
			return 1
		}
	}
	names := make([]string, 0, len(roles))
	for r := range roles {
		names = append(names, r)
	}
	sort.Strings(names)
	for _, agent := range names {
		// a role with no skills changes nothing: no version (it was a new, identical version at every deploy)
		set, err := giveRole(ctx, db, agent, roles[agent])
		if err != nil {
			fmt.Fprintln(os.Stderr, "skills seed:", err)
			return 1
		}
		fmt.Printf("agent %-10s skills %v: %s\n", agent, roles[agent], map[bool]string{true: "set (new version)", false: "left as it is"}[set])
	}
	if err := addNewSkills(ctx, db, filepath.Join(*dir, "shared", "skills", "added.json")); err != nil {
		fmt.Fprintln(os.Stderr, "skills seed:", err)
		return 1
	}
	for _, p := range proj {
		slug := filepath.Base(filepath.Dir(p))
		ents, _ := os.ReadDir(p)
		var list []string
		for _, e := range ents {
			if e.IsDir() {
				list = append(list, e.Name())
			}
		}
		ver, err := setProjectSkills(ctx, db, slug, list)
		if err != nil {
			fmt.Fprintln(os.Stderr, "skills seed:", err)
			return 1
		}
		fmt.Printf("project %-12s skills %v: %s\n", slug, list, map[bool]string{true: "set (new environment version)", false: "left as it is (no such project, or it already lists skills)"}[ver > 0])
	}
	return 0
}

// giveSkills adds to the agent's list the skills it does not hold, as a new agent version, when where holds for its current version (av); false: nothing to do.
func giveSkills(ctx context.Context, db *pgxpool.Pool, agent string, skills []string, where, note string) (bool, error) {
	tag, err := db.Exec(ctx, `WITH cur AS (SELECT av.*, a.id AS aid FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name=$1 AND NOT av.skills @> $2::text[] AND `+where+`),
		nv AS (INSERT INTO ao.agent_versions(agent_id,version,instructions_md,instructions_sha,provider_id,model,subagent_model,effort,harness_name,default_env_id,max_turns,skills,skill_write,permissions,open_web,accept_token_exposure,no_tool_servers,browser,note,created_by,model_family)
		  SELECT aid,version+1,instructions_md,instructions_sha,provider_id,model,subagent_model,effort,harness_name,default_env_id,max_turns,skills || ARRAY(SELECT x FROM unnest($2::text[]) x WHERE x <> ALL(cur.skills)),skill_write,permissions,open_web,accept_token_exposure,no_tool_servers,browser,$3,created_by,model_family FROM cur RETURNING id,agent_id)
		UPDATE ao.agents SET current_version_id=nv.id FROM nv WHERE ao.agents.id=nv.agent_id`, agent, skills, note)
	return tag.RowsAffected() == 1, err
}

// giveRole fills an agent's empty skill list with the skills of its role, without those it was offered before and those another source takes the name of.
func giveRole(ctx context.Context, db *pgxpool.Pool, agent string, skills []string) (bool, error) {
	var empty bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id WHERE a.name=$1 AND cardinality(av.skills)=0)`, agent).Scan(&empty); err != nil || !empty {
		return false, err
	}
	var give []string
	for _, skill := range skills {
		done, err := offered(ctx, db, agent, skill)
		if err != nil {
			return false, err
		}
		if done {
			continue
		}
		_, clash, err := listed(ctx, db, agent, skill)
		if err != nil {
			return false, err
		}
		if clash != "" {
			if err := withhold(ctx, db, agent, skill, clash); err != nil {
				return false, err
			}
			continue
		}
		give = append(give, skill)
	}
	if len(give) == 0 {
		return false, nil
	}
	return giveSkills(ctx, db, agent, give, "cardinality(av.skills)=0", "skills of the role (ao skills seed)")
}

// addNewSkills gives an installed agent the skills the product has since added for its role (added.json: agent to skill names), each once: the history row says it was given
// or why not, so a skill the owner takes away again stays away.
func addNewSkills(ctx context.Context, db *pgxpool.Pool, file string) error {
	b, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil
	}
	var added map[string][]string
	if err == nil {
		err = json.Unmarshal(b, &added)
	}
	if err != nil {
		return fmt.Errorf("added.json: %w", err)
	}
	for agent, skills := range added {
		var there bool
		if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.agents WHERE name=$1 AND current_version_id IS NOT NULL)`, agent).Scan(&there); err != nil {
			return err
		}
		if !there {
			continue
		}
		for _, skill := range skills {
			done, err := offered(ctx, db, agent, skill)
			if err != nil {
				return err
			}
			if done {
				continue
			}
			held, clash, err := listed(ctx, db, agent, skill)
			if err != nil {
				return err
			}
			if clash != "" {
				if err := withhold(ctx, db, agent, skill, clash); err != nil {
					return err
				}
				continue
			}
			if !held {
				if _, err := giveSkills(ctx, db, agent, []string{skill}, "true", "a skill new in this version (ao skills seed)"); err != nil {
					return err
				}
			}
			if err := skillHistory(ctx, db, "skills.added", givenWords(agent, skill)); err != nil {
				return err
			}
		}
	}
	return nil
}

func givenWords(agent, skill string) string { return agent + " was given the skill " + skill }

// withheldWords is how a skip's history line starts: it is matched by agent and skill, since who lists the other copy can change.
func withheldWords(agent, skill string) string {
	return agent + " was not given the skill " + skill + ": "
}

// offered says whether the history holds that the agent was given the skill or had it withheld.
func offered(ctx context.Context, db *pgxpool.Pool, agent, skill string) (done bool, err error) {
	err = db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.history WHERE kind='config' AND ((action='skills.added' AND summary=$1) OR (action='skills.skipped' AND starts_with(summary,$2))))`,
		givenWords(agent, skill), withheldWords(agent, skill)).Scan(&done)
	return done, err
}

// listed reads who already takes the skill's name: the agent's own list and every environment in use (projects and templates, which new projects copy). held: the agent lists
// this box's skill already. clash: who lists another source's skill of that name, and as what.
func listed(ctx context.Context, db *pgxpool.Pool, agent, skill string) (held bool, clash string, err error) {
	rows, err := db.Query(ctx, `SELECT own, who, s FROM (
		SELECT true AS own, a.name AS who, s FROM ao.agents a JOIN ao.agent_versions av ON av.id=a.current_version_id, unnest(av.skills) s WHERE a.name=$1
		UNION ALL SELECT false, coalesce('project '||p.slug, 'the environment template '||e.name), s FROM ao.envs e JOIN ao.env_versions ev ON ev.id=e.current_version_id
			LEFT JOIN ao.projects p ON p.id=e.project_id, unnest(ev.skills) s
			WHERE e.kind<>'retired' AND NOT EXISTS (SELECT 1 FROM ao.project_provision v WHERE v.project_id=p.id AND starts_with(v.step,'purge_'))) l
		ORDER BY own DESC, who, s`, agent)
	if err != nil {
		return false, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var own bool
		var who, name string
		if err := rows.Scan(&own, &who, &name); err != nil {
			return false, "", err
		}
		source, s, err := domain.ParseSkillName(name)
		switch {
		case err != nil || s != skill:
		case source != domain.LocalSource:
			if !held && clash == "" {
				clash = who + " lists " + name
			}
		case own:
			held = true
		}
	}
	return held, clash, rows.Err()
}

func withhold(ctx context.Context, db *pgxpool.Pool, agent, skill, clash string) error {
	return skillHistory(ctx, db, "skills.skipped", withheldWords(agent, skill)+clash+", and a run cannot hold two skills of one name")
}

func skillHistory(ctx context.Context, db *pgxpool.Pool, action, words string) error {
	_, err := db.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary) VALUES ((SELECT id FROM ao.actors WHERE name='system' LIMIT 1),'config',$1,$2)`, action, words)
	if err == nil {
		fmt.Println(words)
	}
	return err
}

// setProjectSkills gives the project's environment the skills list, as a new version, only when its current version lists none and list is not empty.
func setProjectSkills(ctx context.Context, db *pgxpool.Pool, slug string, list []string) (int, error) {
	if len(list) == 0 {
		return 0, nil
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var sys int64
	if err := tx.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system' AND kind='system'`).Scan(&sys); err != nil {
		return 0, fmt.Errorf("the system actor: %w", err)
	}
	ver, err := store.ProjectEnvChange(ctx, tx, slug, "cardinality(ev.skills)=0", sys, store.EnvChange{Skills: list, Note: "skills of the project (ao skills seed)"})
	if err != nil {
		return 0, err
	}
	return ver, tx.Commit(ctx)
}
