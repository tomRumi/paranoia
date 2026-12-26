-- compat: additive
-- A run that reached a limit of its container (PAR-231): which limit, its size and the last tool call that had started (pkg/runlimit). Apart from runs.reason, because pages choose words
-- and links by searching the reason and the call is the agent's own text.
-- down: ALTER TABLE ao.runs DROP COLUMN limit_hit;
-- down: DELETE FROM ao.schema_version WHERE version=763;
SET search_path = ao;

ALTER TABLE runs ADD COLUMN limit_hit jsonb;
