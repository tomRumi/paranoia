-- compat: additive
-- A memory note of a held run (open web, held writes, after research) is set aside as a proposal of kind 'note' (PAR-178): clef screens it, a separate run of the deputy-owner keeps
-- or drops it (a chat marked decides_notes), and the app sends the kept ones to memory. Nobody clicks.
--   queued   waiting for the screen or the decision
--   kept     the deputy-owner keeps it; sent when its whole batch is settled
--   sending  being written to memory; then done or failed
-- The undo removes the notes' text (query_db reads again what its policies no longer leave out) and keeps what the deciding runs did closed as web text.
-- down: UPDATE ao.proposals SET status=CASE WHEN status IN ('queued','kept','sending') THEN 'dropped' ELSE status END, result='the feature was undone', args='{}' WHERE kind='note';
-- down: UPDATE ao.messages SET body='A memory note; its text was removed when the feature was undone.' WHERE memory_note OR chat_id IN (SELECT id FROM ao.chats WHERE decides_notes);
-- down: UPDATE ao.runs SET writes_held=true WHERE chat_id IN (SELECT id FROM ao.chats WHERE decides_notes);
-- down: DROP POLICY IF EXISTS no_research_text ON ao.proposals;
-- down: DROP POLICY IF EXISTS no_research_text ON ao.messages;
-- down: CREATE OR REPLACE FUNCTION ao.web_text_run(run bigint) RETURNS boolean LANGUAGE sql STABLE SET search_path = ao, pg_catalog AS $f$ SELECT EXISTS (SELECT 1 FROM ao.runs r WHERE r.id = run AND (r.open_egress OR r.writes_held)) $f$;
-- down: CREATE POLICY no_research_text ON ao.messages AS RESTRICTIVE FOR SELECT TO ao_query USING (research IS NULL AND research_answer IS NULL AND (run_id IS NULL OR NOT ao.web_text_run(run_id)));
-- down: ALTER TABLE ao.proposals DROP CONSTRAINT proposals_status_check;
-- down: ALTER TABLE ao.proposals ADD CONSTRAINT proposals_status_check CHECK (status IN ('pending','running','done','failed','dropped'));
-- down: ALTER TABLE ao.proposals DROP COLUMN kind, DROP COLUMN screen, DROP COLUMN screen_score, DROP COLUMN screen_tries, DROP COLUMN decide_tries, DROP COLUMN batch, DROP COLUMN deciding_chat, DROP COLUMN verdict_reason, DROP COLUMN waiting, DROP COLUMN told;
-- down: ALTER TABLE ao.chats DROP COLUMN decides_notes, DROP COLUMN notes_of;
-- down: ALTER TABLE ao.messages DROP COLUMN memory_note;
-- down: DELETE FROM ao.mcp_tools WHERE name='decide_notes';
-- down: DELETE FROM ao.schema_version WHERE version=765;
SET search_path = ao;

ALTER TABLE proposals DROP CONSTRAINT proposals_status_check;
ALTER TABLE proposals ADD CONSTRAINT proposals_status_check CHECK (status IN ('pending','running','done','failed','dropped','queued','kept','sending'));
ALTER TABLE proposals
    ADD COLUMN kind text NOT NULL DEFAULT '' CHECK (kind IN ('','note')),
    ADD COLUMN screen text NOT NULL DEFAULT '' CHECK (screen IN ('','clean','off','flagged','unscreened')),
    ADD COLUMN screen_score double precision,
    ADD COLUMN screen_tries int NOT NULL DEFAULT 0,
    ADD COLUMN decide_tries int NOT NULL DEFAULT 0,
    ADD COLUMN batch bigint,                                                    -- the notes of one writing session that are decided and sent together
    ADD COLUMN deciding_chat bigint REFERENCES chats(id) ON DELETE SET NULL,    -- the chat that may decide it now
    ADD COLUMN verdict_reason text NOT NULL DEFAULT '',
    ADD COLUMN waiting text NOT NULL DEFAULT '',                                -- why no decision run has started, as last said in the thread
    ADD COLUMN told boolean NOT NULL DEFAULT false;                             -- the thread has said what became of it
CREATE INDEX proposals_notes_open ON proposals (status, id) WHERE kind='note' AND status IN ('queued','kept','sending');

ALTER TABLE chats
    ADD COLUMN decides_notes boolean NOT NULL DEFAULT false,
    ADD COLUMN notes_of bigint REFERENCES chats(id) ON DELETE SET NULL;         -- the session whose notes it holds a copy of: deleted with it

ALTER TABLE messages ADD COLUMN memory_note boolean NOT NULL DEFAULT false;     -- a thread line about a memory note: not the owner's words, and closed to query_db

INSERT INTO mcp_tools(server_id, name, class, owner_class)
    SELECT id, 'decide_notes', 'read', true FROM mcp_servers WHERE name='deputy_tools' AND removed_at IS NULL
    ON CONFLICT (server_id, name) DO UPDATE SET class='read', owner_class=true;
