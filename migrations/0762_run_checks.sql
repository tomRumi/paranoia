-- compat: additive
-- A check Paranoia runs itself (PAR-23): the broker records the command a run asks for, the app runs it in that run's container and writes how it ended. It is the one record a gate and a
-- tester's pass take as "it ran something": the run's log lines are the agent's to write. The broker may ask and read; only the app writes the result.
-- down: DROP TABLE ao.run_checks;
-- down: DELETE FROM ao.schema_version WHERE version=762;
SET search_path = ao;

CREATE TABLE run_checks (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    run_id bigint NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    card_id bigint NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
    command text NOT NULL,
    state text NOT NULL DEFAULT 'asked' CHECK (state IN ('asked','running','done','unfinished')),
    exit_code int,                                                          -- podman's, set when the command ended by itself
    output text,                                                            -- cleaned of the run's secrets, the middle cut out of a long one
    why text,                                                               -- why it does not count, in words
    created_at timestamptz NOT NULL DEFAULT now(),
    closed_at timestamptz,
    CHECK ((state = 'done') = (exit_code IS NOT NULL))
);
CREATE INDEX run_checks_run ON run_checks (run_id, id);
CREATE INDEX run_checks_card ON run_checks (card_id, id);
CREATE INDEX run_checks_open ON run_checks (state) WHERE state IN ('asked','running');

GRANT SELECT,INSERT,UPDATE,DELETE ON TABLE run_checks TO ao_app;
GRANT SELECT ON TABLE run_checks TO ao_broker;
GRANT INSERT (run_id, card_id, command) ON TABLE run_checks TO ao_broker;
