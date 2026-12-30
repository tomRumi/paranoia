-- compat: additive
-- PAR-298: a card waits to build while a card in work changes the same place. What the engine found, the project's shared lists and documents, and the owner's command to start anyway.
-- The older app reads none of it.
-- down: DELETE FROM ao.commands WHERE kind='start_anyway';
-- down: ALTER TABLE ao.commands DROP CONSTRAINT commands_kind_check, ADD CONSTRAINT commands_kind_check CHECK (kind = ANY (ARRAY['approve','send_back','answer','move','cancel','rerun','decide','restore','publish_unreviewed','answer_for_owner']));
-- down: ALTER TABLE ao.cards DROP COLUMN places, DROP COLUMN merge_only;
-- down: ALTER TABLE ao.projects DROP COLUMN shared_places;
-- down: DELETE FROM ao.schema_version WHERE version=774;

SET search_path = ao;

ALTER TABLE cards ADD COLUMN places jsonb, ADD COLUMN merge_only jsonb;
COMMENT ON COLUMN cards.places IS 'what the comparison with the cards in work found before the card was built (contract.PlacesState)';
COMMENT ON COLUMN cards.merge_only IS 'why a check of this card looks at the merge only (contract.MergeOnly)';
ALTER TABLE projects ADD COLUMN shared_places text NOT NULL DEFAULT '';
COMMENT ON COLUMN projects.shared_places IS 'shared lists and documents, one file or folder a line: they make no card wait';
ALTER TABLE commands DROP CONSTRAINT commands_kind_check, ADD CONSTRAINT commands_kind_check
    CHECK (kind = ANY (ARRAY['approve','send_back','answer','move','cancel','rerun','decide','restore','publish_unreviewed','answer_for_owner','start_anyway']));
