-- compat: additive
-- An open alert wakes the deputy-owner (PAR-198): a look is one turn in a chat of its own (chats.looks_at_alerts), and it holds one finding per alert it was started for. The finding is
-- kept here and not only in the chat, because ended sessions are deleted.
--   going    the turn runs
--   ended    every alert of it has a finding
--   failed   it is over and an alert has none; it is not tried again
--   limit    the model's limit ended it: not a look for the alerts without a finding
-- down: DROP TABLE ao.alert_look_items;
-- down: DROP TABLE ao.alert_looks;
-- down: ALTER TABLE ao.chats DROP COLUMN looks_at_alerts;
-- down: DELETE FROM ao.mcp_tools WHERE name='record_look';
-- down: DELETE FROM ao.settings WHERE key='alert_look_hours';
-- down: DELETE FROM ao.schema_version WHERE version=769;
SET search_path = ao;

ALTER TABLE chats ADD COLUMN looks_at_alerts boolean NOT NULL DEFAULT false;

CREATE TABLE alert_looks (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    chat_id    bigint REFERENCES chats(id) ON DELETE SET NULL,
    started_at timestamptz NOT NULL,
    ended_at   timestamptz,
    state      text NOT NULL DEFAULT 'going' CHECK (state IN ('going','ended','failed','limit')),
    reason     text NOT NULL DEFAULT '',
    run_id     bigint,
    read_only  boolean NOT NULL DEFAULT false
);
CREATE INDEX alert_looks_chat ON alert_looks (chat_id);

CREATE TABLE alert_look_items (
    look_id  bigint NOT NULL REFERENCES alert_looks(id) ON DELETE CASCADE,
    alert_id bigint NOT NULL REFERENCES alerts(id) ON DELETE CASCADE,
    found    text NOT NULL DEFAULT '',
    did      text NOT NULL DEFAULT '',
    card     text NOT NULL DEFAULT '',
    found_at timestamptz,
    PRIMARY KEY (look_id, alert_id)
);
CREATE INDEX alert_look_items_alert ON alert_look_items (alert_id);

INSERT INTO mcp_tools(server_id, name, class, owner_class)
    SELECT id, 'record_look', 'read', true FROM mcp_servers WHERE name='deputy_tools' AND removed_at IS NULL
    ON CONFLICT (server_id, name) DO UPDATE SET class='read', owner_class=true;
