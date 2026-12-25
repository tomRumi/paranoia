-- compat: additive
-- A chat session about a project reaches that project's tool servers after the owner's one click per server and session (PAR-110).
-- WARNING before going down, both by hand:
--   a session ended by a project's archive (ended_why='project') makes the old chats_ended_why_check fail; set those rows to 'button' first;
--   a login typed for one session that is still in ao.secret_refs (session_chat set) becomes an ordinary project credential once the column is gone, offered to every run:
--   end its session so that it is destroyed, or destroy it, first: SELECT name, bao_path FROM ao.secret_refs WHERE session_chat IS NOT NULL AND removed_at IS NULL;
-- down: DROP TABLE ao.session_access;
-- down: DROP FUNCTION ao.server_pin(bigint);
-- down: DROP TRIGGER chats_project_fixed ON ao.chats;
-- down: DROP FUNCTION ao.chats_project_fixed();
-- down: ALTER TABLE ao.chats DROP COLUMN research_seq;
-- down: ALTER TABLE ao.runs DROP COLUMN writes_held;
-- down: ALTER TABLE ao.secret_refs DROP COLUMN session_chat;
-- down: REVOKE SELECT ON ao.chats FROM ao_broker;
-- down: ALTER TABLE ao.chats DROP CONSTRAINT chats_ended_why_check, ADD CONSTRAINT chats_ended_why_check CHECK (ended_why IN ('button','idle'));
-- down: DELETE FROM ao.schema_version WHERE version=753;
SET search_path = ao;

ALTER TABLE chats ADD COLUMN research_seq integer NOT NULL DEFAULT 0;
COMMENT ON COLUMN chats.research_seq IS 'raised each time a research answer (or why there is none) reaches the session; an allowed server confirmed at a lower number waits for one more click';
COMMENT ON COLUMN chats.project_id IS 'the project the session is about, chosen when it was made and never changed; null: none';

CREATE FUNCTION chats_project_fixed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.project_id IS DISTINCT FROM OLD.project_id THEN
        RAISE EXCEPTION 'the project of a chat session is chosen when it is made and cannot be changed';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER chats_project_fixed BEFORE UPDATE ON chats FOR EACH ROW EXECUTE FUNCTION chats_project_fixed();

ALTER TABLE chats DROP CONSTRAINT chats_ended_why_check, ADD CONSTRAINT chats_ended_why_check CHECK (ended_why IN ('button','idle','project'));

ALTER TABLE runs ADD COLUMN writes_held boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN runs.writes_held IS 'a typed turn of a session about a project whose agent has open web on: it gets no open web, and its writes are still the owner''s click';

-- No foreign key on purpose: a login of one session must never turn into a normal project credential when the session goes.
ALTER TABLE secret_refs ADD COLUMN session_chat bigint;
COMMENT ON COLUMN secret_refs.session_chat IS 'a login typed for one chat session only: no other run is given it, no picker offers it, and it is destroyed when the session ends';

CREATE FUNCTION server_pin(server bigint) RETURNS jsonb LANGUAGE sql STABLE AS $$
    SELECT jsonb_build_object('url', url, 'scheme', auth_scheme, 'rw', rw_secret_ref_id, 'ro', ro_secret_ref_id, 'ro_strategy', ro_strategy, 'user', user_secret_ref_id)
    FROM ao.mcp_servers WHERE id = server AND removed_at IS NULL
$$;

CREATE TABLE session_access (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    chat_id bigint NOT NULL REFERENCES chats(id) ON DELETE CASCADE,
    server_id bigint NOT NULL REFERENCES mcp_servers(id) ON DELETE CASCADE,
    ssh_user text NOT NULL DEFAULT '',
    ssh_host text NOT NULL DEFAULT '',
    reason text NOT NULL,
    state text NOT NULL DEFAULT 'requested' CHECK (state IN ('requested','allowed','refused','taken_back','ended')),
    run_id bigint REFERENCES runs(id) ON DELETE SET NULL,
    requested_at timestamp with time zone NOT NULL DEFAULT now(),
    decided_by bigint REFERENCES actors(id),
    decided_at timestamp with time zone,
    closed_at timestamp with time zone,
    pin jsonb NOT NULL DEFAULT '{}',
    scheme text NOT NULL DEFAULT '',
    cred_ref_id bigint REFERENCES secret_refs(id) ON DELETE SET NULL,
    user_ref_id bigint REFERENCES secret_refs(id) ON DELETE SET NULL,
    known_hosts text NOT NULL DEFAULT '',
    fingerprint text NOT NULL DEFAULT '',
    confirmed_research integer NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX session_access_open ON session_access (chat_id, server_id, ssh_user, ssh_host) WHERE state IN ('requested','allowed');
CREATE INDEX session_access_chat ON session_access (chat_id);
COMMENT ON TABLE session_access IS 'what a chat session about a project asked to reach and what the owner said; the broker reads it before every call';
COMMENT ON COLUMN session_access.ssh_host IS 'for an SSH server: host:port as the broker dials it; empty otherwise';
COMMENT ON COLUMN session_access.pin IS 'what the owner saw when allowing (address, sign-in, credential, read-only and its read tools); a difference asks again';
GRANT SELECT, INSERT, UPDATE, DELETE ON session_access TO ao_app;
GRANT SELECT, INSERT, UPDATE (state, reason, closed_at) ON session_access TO ao_broker;
GRANT SELECT ON chats TO ao_broker;
