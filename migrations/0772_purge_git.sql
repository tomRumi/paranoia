-- compat: additive
-- PAR-230: a project's delete records a step of its own for the git copy on this server.
-- down: DELETE FROM ao.project_provision WHERE step='purge_git';
-- down: ALTER TABLE ao.project_provision DROP CONSTRAINT project_provision_step_check, ADD CONSTRAINT project_provision_step_check CHECK (step IN ('memory','vault','purge_repo','purge_memory','purge_vault'));
-- down: DELETE FROM ao.schema_version WHERE version=772;
SET search_path = ao;

ALTER TABLE project_provision DROP CONSTRAINT project_provision_step_check, ADD CONSTRAINT project_provision_step_check CHECK (step IN ('memory','vault','purge_repo','purge_memory','purge_vault','purge_git'));
