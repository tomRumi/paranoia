-- compat: additive
-- PAR-174: the commit a run was given, and the owner's command to publish commits no review or test has seen.
ALTER TABLE ao.runs ADD COLUMN head_sha text;
ALTER TABLE ao.commands DROP CONSTRAINT commands_kind_check;
ALTER TABLE ao.commands ADD CONSTRAINT commands_kind_check CHECK (kind = ANY (ARRAY['approve', 'send_back', 'answer', 'move', 'cancel', 'rerun', 'decide', 'restore', 'publish_unreviewed']));
-- down: ALTER TABLE ao.runs DROP COLUMN head_sha;
-- down: DELETE FROM ao.commands WHERE kind='publish_unreviewed';
-- down: ALTER TABLE ao.commands DROP CONSTRAINT commands_kind_check;
-- down: ALTER TABLE ao.commands ADD CONSTRAINT commands_kind_check CHECK (kind = ANY (ARRAY['approve', 'send_back', 'answer', 'move', 'cancel', 'rerun', 'decide', 'restore']));
-- down: DELETE FROM ao.schema_version WHERE version=758;
