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

	"agent_orchestrator/pkg/store"
)

// skillsCmd: `ao skills seed` puts the shared skills (seed/shared/skills/<name>/) and every project's own (<seed-dir>/projects/<slug>/skills/<name>/; the product seed ships none) on the main branch of skills.git, then makes the
// lists the GUI shows: each agent's Config lists the skills of its role (seed/shared/skills/roles.json) and each project lists the skills of its own folder. A list is only set where it is empty,
// as a new agent version like any Config save, so a list the owner has edited is never put back; a skill the product adds for a role (added.json) is added to it once. Safe to run again.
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
		set, err := giveSkills(ctx, db, agent, roles[agent], "cardinality(av.skills)=0", "skills of the role (ao skills seed)")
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

// addNewSkills gives an installed agent the skills the product has since added for its role (added.json: agent to skill names), each once: the history row says it was given,
// so a skill the owner takes away again stays away.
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
		for _, skill := range skills {
			given := agent + " was given the skill " + skill
			var done bool
			if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ao.history WHERE kind='config' AND action='skills.added' AND summary=$1)
				OR NOT EXISTS (SELECT 1 FROM ao.agents WHERE name=$2 AND current_version_id IS NOT NULL)`, given, agent).Scan(&done); err != nil {
				return err
			}
			if done {
				continue
			}
			if _, err := giveSkills(ctx, db, agent, []string{skill}, "true", "a skill new in this version (ao skills seed)"); err != nil {
				return err
			}
			if _, err := db.Exec(ctx, `INSERT INTO ao.history(actor_id,kind,action,summary) VALUES ((SELECT id FROM ao.actors WHERE name='system' LIMIT 1),'config','skills.added',$1)`, given); err != nil {
				return err
			}
			fmt.Println(given)
		}
	}
	return nil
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
