-- compat: additive
-- PAR-273: how many runs in a row of a scheduled task ended on the model's limit (pkg/schedule).
-- down: ALTER TABLE ao.schedules DROP COLUMN limit_runs;
-- down: DELETE FROM ao.schema_version WHERE version=773;

SET search_path = ao;

ALTER TABLE schedules ADD COLUMN limit_runs integer NOT NULL DEFAULT 0;
