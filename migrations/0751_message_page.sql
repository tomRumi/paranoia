-- compat: additive
-- The deputy-owner's pane (PAR-49): the page the owner was on when a message was sent from beside it: address, title, project and card, as the app checked them. NULL = none sent.
-- down: ALTER TABLE ao.messages DROP COLUMN page;
-- down: DELETE FROM ao.schema_version WHERE version=751;
SET search_path = ao;
ALTER TABLE messages ADD COLUMN page jsonb;
