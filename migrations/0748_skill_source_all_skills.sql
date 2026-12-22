-- compat: additive
-- 0748: a skill source can give every run all its skills. skill_sources.all_skills (default off) is the switch on Resources → Skills, "Every run gets all its skills": when it is on,
-- the plan of every run (of every agent, the deputy-owner's chat too) names the source (RunPlan.Sources), and the launcher mounts each skill the source holds at the commit the run
-- uses, besides the skills the agent's and the project's lists name. The lists are unchanged. The binary before this one never reads the column: a rollback of the binaries alone is safe.
-- down: ALTER TABLE ao.skill_sources DROP COLUMN all_skills;
-- down: DELETE FROM ao.schema_version WHERE version=748;
SET search_path = ao;

ALTER TABLE skill_sources ADD COLUMN all_skills boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN skill_sources.all_skills IS 'every run is given every skill of this source, at the commit the run uses, whatever the agent''s and the project''s lists name';
