-- compat: additive
-- The memory service's curation (PAR-232): a scheduled task the app runs itself (schedules.duty 'memory'), in which the deputy-owner verifies or retires the notes nobody verified and
-- answers the service's own merge prompt. memory_record is who decided a note; only the owner's records are ground for an answer given for the owner.
-- The undo keeps memory_record and memory_baseline: an older release counts every verified note as ground, the deputy-owner's too (the service cannot unverify), and a later
-- release must still know which of them were the deputy-owner's. Without the records the baseline would copy them as the owner's.
-- down: UPDATE ao.schedules SET removed_at=now(), enabled=false WHERE duty='memory' AND removed_at IS NULL;
-- down: UPDATE ao.messages SET body='A memory note; its text was removed when the feature was undone.' WHERE chat_id IN (SELECT id FROM ao.chats WHERE curates_step<>'');
-- down: UPDATE ao.runs SET writes_held=true, result=NULL WHERE chat_id IN (SELECT id FROM ao.chats WHERE curates_step<>'');
-- down: DROP POLICY IF EXISTS no_research_text ON ao.messages;
-- down: CREATE OR REPLACE FUNCTION ao.web_text_run(run bigint) RETURNS boolean LANGUAGE sql STABLE SET search_path = ao, pg_catalog AS $f$ SELECT EXISTS (SELECT 1 FROM ao.runs r LEFT JOIN ao.chats c ON c.id = r.chat_id WHERE r.id = run AND (r.open_egress OR r.writes_held OR c.decides_notes)) $f$;
-- down: CREATE POLICY no_research_text ON ao.messages AS RESTRICTIVE FOR SELECT TO ao_query USING (research IS NULL AND research_answer IS NULL AND NOT memory_note AND (run_id IS NULL OR NOT ao.web_text_run(run_id)) AND NOT EXISTS (SELECT 1 FROM ao.chats c WHERE c.id = chat_id AND c.decides_notes));
-- down: DROP TABLE ao.memory_submit;
-- down: ALTER TABLE ao.chats DROP COLUMN curates_project, DROP COLUMN curates_step;
-- down: ALTER TABLE ao.schedules DROP COLUMN duty;
-- down: DELETE FROM ao.mcp_tools WHERE name IN ('curate_note','submit_memory_pages');
-- down: DELETE FROM ao.schema_version WHERE version=768;
SET search_path = ao;

ALTER TABLE schedules ADD COLUMN duty text NOT NULL DEFAULT '' CHECK (duty IN ('','memory'));

ALTER TABLE chats
    ADD COLUMN curates_project bigint REFERENCES projects(id) ON DELETE CASCADE,
    ADD COLUMN curates_step text NOT NULL DEFAULT '' CHECK (curates_step IN ('','decide','merge')); -- the fence keys on this; a deleted project's curation sessions are forgotten first (pkg/provision)

-- one row per note somebody decided or was asked to decide; note is the service's id
CREATE TABLE IF NOT EXISTS memory_record (
    project_id bigint NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    note text NOT NULL,
    state text NOT NULL CHECK (state IN ('offered','verified','left','retired','merged')),
    who text NOT NULL CHECK (who IN ('owner','deputy-owner')),
    body text NOT NULL DEFAULT '',        -- the note's text as it was decided: a merged note is gone from the service
    chat_id bigint,                       -- the run's chat a note is offered to
    stopped_at timestamptz,               -- the owner stopped a merged note being ground
    at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, note)
);

-- the one time a project's verified notes were copied as the owner's, before any deputy-owner verified one; merge_max is how many notes one merge is given
CREATE TABLE IF NOT EXISTS memory_baseline (
    project_id bigint PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    merge_max int NOT NULL DEFAULT 40 CHECK (merge_max BETWEEN 1 AND 40),
    at timestamptz NOT NULL DEFAULT now()
);

-- the notes handed to the service to merge and not yet looked at again
CREATE TABLE memory_submit (
    project_id bigint NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    note text NOT NULL,
    PRIMARY KEY (project_id, note)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON memory_record, memory_baseline, memory_submit TO ao_app;

INSERT INTO mcp_tools(server_id, name, class, owner_class)
    SELECT s.id, t.name, 'read', true FROM mcp_servers s, (VALUES ('curate_note'),('submit_memory_pages')) t(name) WHERE s.name='deputy_tools' AND s.removed_at IS NULL
    ON CONFLICT (server_id, name) DO UPDATE SET class='read', owner_class=true;
