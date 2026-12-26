-- compat: additive
-- Triage decides which steps of its workflow work on a card (PAR-56): the card holds the choice; empty means every step. A workflow with per-card marks cannot be read by an older
-- release: before going back to one, restore the workflow versions without the marks (an older release that saves such a workflow also drops an evidence entry's "made by" without saying so).
-- down: ALTER TABLE ao.cards DROP COLUMN step_choice;
-- down: DELETE FROM ao.schema_version WHERE version=764;
SET search_path = ao;

ALTER TABLE cards ADD COLUMN step_choice jsonb;
