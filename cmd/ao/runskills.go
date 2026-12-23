package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	domain "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/launcher"
	"agent_orchestrator/pkg/ready"
	"agent_orchestrator/pkg/skills"
	"agent_orchestrator/pkg/store"
)

// skillMounts is the Skills hook of the walled launcher (design v3 M4 §6.1): the skills of the plan the run's grant recorded (runs.plan), each placed by the Skill sources
// service (Resolve: its source's commit and that commit's export) and mounted on its own at /skills/<name>. The commits are written on the run (skill_commits {source: commit},
// skills_commit the local source's), and a run that is prepared again keeps them, so its skills never move under it. An agent with skill_write also gets a clone on the
// branch skill/<card>/<agent> in the run's own directory.
func skillMounts(pool *pgxpool.Pool, st *skills.Store, runDir string) func(context.Context, contract.WakeSpec) (launcher.SkillMounts, error) {
	src := skillSourceService(store.UnitOfWork{DB: pool}, st, nil, nil)
	return func(ctx context.Context, sp contract.WakeSpec) (launcher.SkillMounts, error) {
		var run int64
		var write bool
		var kept []byte
		if err := pool.QueryRow(ctx, `SELECT r.id, av.skill_write, r.skill_commits FROM ao.runs r JOIN ao.agent_versions av ON av.id=r.agent_version_id WHERE r.run_key=$1`,
			sp.RunKey).Scan(&run, &write, &kept); err != nil {
			return launcher.SkillMounts{}, err
		}
		plan, _, ok, err := store.RecordedPlan(ctx, pool, run)
		if err != nil {
			return launcher.SkillMounts{}, err
		}
		if !ok {
			return launcher.SkillMounts{}, fmt.Errorf("run %s has no recorded plan, so its skills are not known (its grant records the plan when it opens)", sp.RunKey)
		}
		var names []string
		for _, k := range plan.Skills {
			names = append(names, k.Name)
		}
		got, err := src.ResolveAll(ctx, names, plan.Sources) // plus every skill of the sources the plan names (their switch "Every run gets all its skills")
		if err != nil {
			return launcher.SkillMounts{}, skillProblem(err)
		}
		if got, err = keepCommits(ctx, st, got, kept); err != nil {
			return launcher.SkillMounts{}, err
		}
		m, commits, err := placeSkills(got)
		if err != nil {
			return launcher.SkillMounts{}, err
		}
		raw, _ := json.Marshal(commits) // a map of strings always marshals
		if _, err := pool.Exec(ctx, `UPDATE ao.runs SET skill_commits=$2::jsonb, skills_commit=coalesce(nullif($3,''), skills_commit) WHERE id=$1`, run, string(raw), commits[domain.LocalSource]); err != nil {
			return launcher.SkillMounts{}, err
		}
		if write {
			m.Write = filepath.Join(runDir, sp.Name, "skills-new")
			if err := st.Clone(ctx, m.Write, "skill/"+sp.CardKey+"/"+sp.Agent); err != nil {
				return launcher.SkillMounts{}, err
			}
			os.Chmod(m.Write, 0o777) // the container's user is the app's own uid (keep-id), as for /work
		}
		return m, nil
	}
}

// skillProblem turns the refusal of Resolve (a skill no source holds, a source that does not exist or was never fetched, two skills of one name) into a configuration finding: the
// owner fixes the list, so the card is Blocked INFRA in the refusal's words and Re-run follows the fix, instead of three failed starts and "gave up ... prepare: skills". An error that
// is not such a refusal (this box cannot read the store now) stays an error: it comes back by itself.
func skillProblem(err error) error {
	var rf contract.Refusal
	if err == nil || !errors.As(err, &rf) || rf.Code == 503 {
		return err
	}
	return &ready.ProblemError{Problem: ready.Problem{Code: "skill_missing", Class: ready.Configuration,
		Text: rf.Text + " Take it off the agent's Settings (Skills) or the project's Environment (Skills), or add the source on Resources → Skills, then Re-run."}}
}

// keepCommits gives a run that was placed before (skill_commits recorded) the same commits again: a source's head may have moved since, the run's skills do not.
func keepCommits(ctx context.Context, st *skills.Store, got []domain.ResolvedSkill, kept []byte) ([]domain.ResolvedSkill, error) {
	var at map[string]string
	if len(kept) == 0 || json.Unmarshal(kept, &at) != nil {
		return got, nil
	}
	for i, r := range got {
		if c, ok := at[r.Source]; ok && c != r.Commit {
			dir, err := st.ExportAt(ctx, r.Source, c)
			if err != nil {
				return nil, fmt.Errorf("the skill %s: its source %s at the run's commit %s cannot be read: %v", r.Name, r.Source, c, err)
			}
			got[i].Commit, got[i].ExportDir = c, dir
		}
	}
	return got, nil
}

// placeSkills is one mount per skill: the skill's folder in its export, a plain folder (a source's export holds what a remote repository put there, and a folder that is a
// symbolic link could point at a file of this box: it is never mounted), each name once under /skills (Resolve refuses two skills of one name), with the skills whose SKILL.md says user-invocable: false
// (Hidden: the run's evidence compares without them). It returns the commit of each source.
func placeSkills(got []domain.ResolvedSkill) (launcher.SkillMounts, map[string]string, error) {
	var m launcher.SkillMounts
	commits := map[string]string{}
	for _, r := range got {
		dir := filepath.Join(r.ExportDir, r.Name)
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			return m, nil, fmt.Errorf("the skill %s cannot be mounted: %s is not a plain folder in the export of its source at %s", domain.QualifiedSkill(r.Source, r.Name), r.Name, r.Commit)
		}
		commits[r.Source] = r.Commit
		m.Skills = append(m.Skills, launcher.SkillMount{Name: r.Name, HostDir: dir})
		if skills.HiddenPlain(r.ExportDir, r.Name) {
			m.Hidden = append(m.Hidden, r.Name)
		}
	}
	return m, commits, nil
}

// recordGiven is the Gave hook: the launcher's half of runs.received (design v3 M4 §6.3), replaced on every prepare, the harness's half kept.
func recordGiven(pool *pgxpool.Pool) func(context.Context, contract.WakeSpec, launcher.Given) error {
	return func(ctx context.Context, sp contract.WakeSpec, g launcher.Given) error {
		raw, _ := json.Marshal(g) // strings and lists of them
		_, err := pool.Exec(ctx, `UPDATE ao.runs SET received=coalesce(received,'{}'::jsonb) || jsonb_build_object('launcher', $2::jsonb) WHERE run_key=$1 AND log_deleted_at IS NULL`, sp.RunKey, string(raw))
		return err
	}
}
