-- compat: additive
-- The deputy-owner runs a project from card to card (PAR-136): the owner's order of the cards, the pause and stop of a project, one row per event the deputy-owner is woken for,
-- the chat such a run is bound to, and the never-alone mark of a question. The older app reads none of it and writes the same columns as before.
-- down: ALTER TABLE ao.commands DROP CONSTRAINT commands_kind_check, ADD CONSTRAINT commands_kind_check CHECK (kind = ANY (ARRAY['approve','send_back','answer','move','cancel','rerun','decide','restore','publish_unreviewed'])) NOT VALID;
-- down: DROP TRIGGER cards_close_deputy_decision ON ao.cards;
-- down: DROP FUNCTION ao.close_deputy_decision();
-- down: DROP TABLE ao.deputy_wakes, ao.project_runs;
-- down: ALTER TABLE ao.inbox_items DROP COLUMN never_alone;
-- down: ALTER TABLE ao.chats DROP COLUMN runs_project_id;
-- down: ALTER TABLE ao.cards DROP COLUMN run_position;
-- down: DELETE FROM ao.schema_version WHERE version=759;
SET search_path = ao;
ALTER TABLE cards ADD COLUMN run_position integer CHECK (run_position > 0);
COMMENT ON COLUMN cards.run_position IS 'the place of the card in the owner''s order for the deputy-owner; null: not in it';
CREATE UNIQUE INDEX cards_run_position ON cards (project_id, run_position) WHERE run_position IS NOT NULL;
CREATE TABLE project_runs (
    project_id bigint PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    paused boolean NOT NULL DEFAULT false,
    stopped text NOT NULL DEFAULT '',
    stopped_at timestamp with time zone,
    since timestamp with time zone NOT NULL DEFAULT now()
);
COMMENT ON COLUMN project_runs.since IS 'when the order was first saved or the owner last pressed Resume: blocks and removals before it do not count';
CREATE TABLE deputy_wakes (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event text NOT NULL UNIQUE,
    project_id bigint NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    card_id bigint NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('block','question','prepare')),
    node text NOT NULL DEFAULT '',
    tag text NOT NULL DEFAULT '',
    attempts integer NOT NULL DEFAULT 0,
    chat_id bigint REFERENCES chats(id) ON DELETE SET NULL,
    run_id bigint REFERENCES runs(id) ON DELETE SET NULL,
    outcome text NOT NULL DEFAULT '',
    decision_id bigint REFERENCES decisions(id) ON DELETE SET NULL,
    created_at timestamp with time zone NOT NULL DEFAULT now()
);
CREATE INDEX deputy_wakes_card ON deputy_wakes (card_id);
ALTER TABLE chats ADD COLUMN runs_project_id bigint REFERENCES projects(id) ON DELETE CASCADE;
COMMENT ON COLUMN chats.runs_project_id IS 'the one project the woken runs of this chat may act on';
ALTER TABLE inbox_items ADD COLUMN never_alone text NOT NULL DEFAULT '';
ALTER TABLE commands DROP CONSTRAINT commands_kind_check, ADD CONSTRAINT commands_kind_check
    CHECK (kind = ANY (ARRAY['approve','send_back','answer','move','cancel','rerun','decide','restore','publish_unreviewed','answer_for_owner']));
CREATE FUNCTION close_deputy_decision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE ao.inbox_items SET status='resolved', resolved_at=now(), unread=false, answer='the card moved on'
        WHERE status='open' AND decision_id IN (SELECT decision_id FROM ao.deputy_wakes WHERE card_id=NEW.id AND decision_id IS NOT NULL);
    UPDATE ao.decisions SET status='superseded'
        WHERE status='waiting' AND id IN (SELECT decision_id FROM ao.deputy_wakes WHERE card_id=NEW.id AND decision_id IS NOT NULL);
    RETURN NULL;
END $$;
CREATE TRIGGER cards_close_deputy_decision AFTER UPDATE ON cards FOR EACH ROW
    WHEN (OLD.state IS DISTINCT FROM NEW.state OR OLD.engine_node IS DISTINCT FROM NEW.engine_node OR OLD.placement_seq IS DISTINCT FROM NEW.placement_seq)
    EXECUTE FUNCTION close_deputy_decision();
GRANT SELECT, INSERT, UPDATE, DELETE ON project_runs, deputy_wakes TO ao_app;
-- the broker reads which project a woken run is bound to
GRANT SELECT(id, runs_project_id) ON ao.chats TO ao_broker;
