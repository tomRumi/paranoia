-- ops/config-export-role.sql : the database role ao_export, which `ao config export` runs as on the box (ops/config-export-live.sh). Read only by grant, not by the client: SELECT on
-- exactly the tables the export reads (pkg/configexport queries; TestConfigBackendExportRoleReadsOnlyConfig holds the two together), nothing on any other table (users, sessions,
-- cards, runs ...). Run in one transaction by ops/config-export-role.sh as postgres; a second run changes nothing. Login is peer auth, as for ao_app and ao_broker.
DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='ao_export') THEN CREATE ROLE ao_export LOGIN; END IF; END $$;
ALTER ROLE ao_export LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS;
ALTER ROLE ao_export SET default_transaction_read_only = on;
REVOKE ALL ON ALL TABLES IN SCHEMA ao FROM ao_export;
REVOKE ALL ON ALL SEQUENCES IN SCHEMA ao FROM ao_export;
GRANT USAGE ON SCHEMA ao TO ao_export;
GRANT SELECT ON ao.actors, ao.agent_versions, ao.agents, ao.env_versions, ao.envs, ao.instruction_versions, ao.mcp_servers, ao.mcp_tools, ao.project_image_versions, ao.project_targets,
  ao.projects, ao.provider_models, ao.providers, ao.secret_refs, ao.settings, ao.skill_sources, ao.code_hosts, ao.workflow_versions, ao.workflows TO ao_export;
