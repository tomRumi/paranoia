-- compat: additive
-- The weekly review (PAR-203): a second scheduled task with a fixed key (schedules.duty 'review'), an ordinary turn of the deputy-owner to whose prompt Paranoia adds what it measured; and
-- what a proposal of the deputy-owner names: its evidence cards, the figure of the report that should move, and that figure before and (once its 28 days are over) after.
-- An older release with PAR-232 would run memory curation for the review's row, so the undo removes it first: turn the task off before going back to an older release.
-- down: UPDATE ao.schedules SET removed_at=coalesce(removed_at, now()), enabled=false, duty='' WHERE duty='review';
-- down: ALTER TABLE ao.schedules DROP CONSTRAINT schedules_duty_check, ADD CONSTRAINT schedules_duty_check CHECK (duty IN ('','memory'));
-- down: DROP TABLE ao.card_proposals;
-- down: DELETE FROM ao.schema_version WHERE version=770;
SET search_path = ao;

ALTER TABLE schedules DROP CONSTRAINT schedules_duty_check, ADD CONSTRAINT schedules_duty_check CHECK (duty IN ('','memory','review'));

CREATE TABLE card_proposals (
    card_id     bigint PRIMARY KEY REFERENCES cards(id) ON DELETE CASCADE,
    evidence    bigint[] NOT NULL DEFAULT '{}',   -- the cards it names as evidence
    figure      text NOT NULL DEFAULT '',         -- '' : none (a proposal from chat may name none)
    project     text NOT NULL DEFAULT '',         -- the figure's project and step
    step        text NOT NULL DEFAULT '',
    before_num  double precision NOT NULL DEFAULT 0,
    before_den  double precision NOT NULL DEFAULT 0,
    measured_at timestamptz NOT NULL DEFAULT now(),
    after_from  timestamptz,                      -- the Done the stored "after" is counted from; NULL: its 28 days are not over
    after_num   double precision,
    after_den   double precision
);

GRANT SELECT, INSERT, UPDATE, DELETE ON card_proposals TO ao_app;
