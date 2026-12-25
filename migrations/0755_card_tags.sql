-- compat: additive
-- Tags on cards (PAR-191). The names belong to a project; a card has any number of them. Nothing hangs on a tag: no rule, permission or workflow step reads one.
-- project_id on card_tags is there for the two keys below only: a card can never carry a tag of another project.
-- WARNING before going down: the tags and which card had which are lost.
-- down: DROP TABLE ao.card_tags;
-- down: DROP TABLE ao.tags;
-- down: ALTER TABLE ao.cards DROP CONSTRAINT cards_id_project_key;
-- down: DELETE FROM ao.schema_version WHERE version=755;
SET search_path = ao;

ALTER TABLE cards ADD CONSTRAINT cards_id_project_key UNIQUE (id, project_id);

CREATE TABLE tags (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id bigint NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name       text NOT NULL CHECK (name <> '' AND char_length(name) <= 40),
    colour     smallint NOT NULL CHECK (colour BETWEEN 1 AND 8),
    UNIQUE (id, project_id)
);
CREATE UNIQUE INDEX tags_name ON tags (project_id, lower(name));
COMMENT ON TABLE tags IS 'the tag names of a project; colour is one of the eight --tag-N tokens of the design system, given when the name is first used';

CREATE TABLE card_tags (
    card_id    bigint NOT NULL,
    tag_id     bigint NOT NULL,
    project_id bigint NOT NULL,
    PRIMARY KEY (card_id, tag_id),
    FOREIGN KEY (card_id, project_id) REFERENCES cards (id, project_id) ON DELETE CASCADE,
    FOREIGN KEY (tag_id, project_id) REFERENCES tags (id, project_id) ON DELETE CASCADE
);
CREATE INDEX card_tags_tag ON card_tags (tag_id);

GRANT SELECT, INSERT, UPDATE, DELETE ON tags, card_tags TO ao_app;
GRANT SELECT, INSERT ON tags, card_tags TO ao_broker;
