-- compat: additive
-- A card in the Backlog can wait for other cards of its project (PAR-225, "after PAR-N"): the deputy-owner does not start it by itself before each of them is Done. A wait
-- is gone once the waiting card leaves the Backlog or is closed; the named card may come and go. An older release ignores the table and starts such a card as before.
-- down: DROP TRIGGER cards_drop_waits ON ao.cards;
-- down: DROP FUNCTION ao.drop_card_waits();
-- down: DROP TABLE ao.card_waits;
-- down: DELETE FROM ao.schema_version WHERE version=761;
SET search_path = ao;
CREATE TABLE card_waits (
    card_id bigint NOT NULL,
    after_id bigint NOT NULL,
    project_id bigint NOT NULL,
    PRIMARY KEY (card_id, after_id),
    CHECK (card_id <> after_id),
    FOREIGN KEY (card_id, project_id) REFERENCES cards (id, project_id) ON DELETE CASCADE,
    FOREIGN KEY (after_id, project_id) REFERENCES cards (id, project_id) ON DELETE CASCADE
);
CREATE INDEX card_waits_after ON card_waits (after_id);
CREATE FUNCTION drop_card_waits() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM ao.card_waits WHERE card_id=NEW.id;
    RETURN NULL;
END $$;
CREATE TRIGGER cards_drop_waits AFTER UPDATE ON cards FOR EACH ROW
    WHEN (OLD.state='idle' AND NEW.state<>'idle' OR OLD.backlog_list<>'closed' AND NEW.backlog_list='closed')
    EXECUTE FUNCTION drop_card_waits();
GRANT SELECT, INSERT, DELETE ON card_waits TO ao_app;
