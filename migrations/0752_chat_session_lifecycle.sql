-- compat: additive
-- Chat sessions are renamed, stopped, ended and deleted (PAR-105). A constraint is dropped and made again, and the file is still additive: the older app reads and writes the same
-- columns; only what a delete of a chat does to its runs changes (they stay, with no chat, instead of going with it).
-- The last statements remove the sessions an earlier version stored for a page that was only opened: no message, no run, no schedule. There is nothing in them to bring back.
-- down: ALTER TABLE ao.runs DROP CONSTRAINT runs_chat_fk, ADD CONSTRAINT runs_chat_fk FOREIGN KEY (chat_id) REFERENCES ao.chats(id) ON DELETE CASCADE;
-- down: ALTER TABLE ao.runs DROP COLUMN log_deleted_at;
-- down: ALTER TABLE ao.chats DROP COLUMN ended_at, DROP COLUMN ended_why, DROP COLUMN ended_by, DROP COLUMN ending, DROP COLUMN first_key;
-- down: ALTER TABLE ao.messages DROP COLUMN stopped;
-- down: DROP TABLE ao.file_trash;
-- down: DELETE FROM ao.schema_version WHERE version=752;
SET search_path = ao;
ALTER TABLE chats
    ADD COLUMN ended_at timestamp with time zone,
    ADD COLUMN ended_why text CHECK (ended_why IN ('button','idle')),
    ADD COLUMN ended_by bigint REFERENCES actors(id),
    ADD COLUMN ending text[] NOT NULL DEFAULT '{}',
    ADD COLUMN first_key text;
COMMENT ON COLUMN chats.ending IS 'the functions registered for a session end that have not succeeded yet; the session is neither reopened nor deleted while one is left';
COMMENT ON COLUMN chats.first_key IS 'the send key of the message that made the session, so the same form sent twice makes one';
CREATE UNIQUE INDEX chats_first_key ON chats (agent_id, created_by, first_key) WHERE first_key IS NOT NULL;
ALTER TABLE messages ADD COLUMN stopped boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN messages.stopped IS 'the line that says a person stopped the answer: not a failure';
ALTER TABLE runs ADD COLUMN log_deleted_at timestamp with time zone;
COMMENT ON COLUMN runs.log_deleted_at IS 'when the session of this run was deleted: its log, tool calls and words are gone and nothing collects them again';
ALTER TABLE runs DROP CONSTRAINT runs_chat_fk, ADD CONSTRAINT runs_chat_fk FOREIGN KEY (chat_id) REFERENCES chats(id) ON DELETE SET NULL;
CREATE TABLE file_trash (sha256 text PRIMARY KEY, queued_at timestamp with time zone NOT NULL DEFAULT now());
COMMENT ON TABLE file_trash IS 'stored files of deleted sessions that still have to be moved to the trash folder';
GRANT SELECT, INSERT, UPDATE, DELETE ON file_trash TO ao_app;
DELETE FROM chats c WHERE c.schedule_id IS NULL
    AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.chat_id=c.id)
    AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.chat_id=c.id)
    AND NOT EXISTS (SELECT 1 FROM research_scratch s WHERE s.chat_id=c.id);
