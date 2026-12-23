-- compat: additive
-- "Latest <family>" (PAR-51): an agent version may hold a family of Claude models. model keeps the exact id that was newest when the version was saved (its foreign key holds, and an older
-- app runs the agent on it); NULL = the agent holds that exact model.
-- down: ALTER TABLE ao.agent_versions DROP COLUMN model_family;
-- down: DELETE FROM ao.schema_version WHERE version=750;
SET search_path = ao;
ALTER TABLE agent_versions ADD COLUMN model_family text;
