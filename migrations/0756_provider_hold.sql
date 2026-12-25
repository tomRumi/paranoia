-- compat: additive
-- A model provider whose subscription limit is reached starts no run until the hold ends (pkg/hold, PAR-187).
-- The binary before this one never names the columns: a rollback of the binaries alone is safe.
ALTER TABLE ao.providers
  ADD COLUMN hold_since timestamptz,          -- when this episode began; NULL: no hold
  ADD COLUMN hold_until timestamptz,          -- the named reset, or the next try when no time was named
  ADD COLUMN hold_seen timestamptz,           -- the last time work was held back by it
  ADD COLUMN hold_kind text,                  -- "session limit", "weekly limit" ...
  ADD COLUMN hold_timed boolean NOT NULL DEFAULT false;  -- the provider named the time
-- down: ALTER TABLE ao.providers DROP COLUMN hold_since, DROP COLUMN hold_until, DROP COLUMN hold_seen, DROP COLUMN hold_kind, DROP COLUMN hold_timed;
-- down: DELETE FROM ao.schema_version WHERE version=756;
