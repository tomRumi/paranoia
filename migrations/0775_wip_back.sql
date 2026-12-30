-- compat: additive
-- PAR-320: a card that waits for a person holds no work-in-progress place. wip_back marks it for the next free one, before any card that has not started. The older app reads none of it.
-- A Checks step that waits for that place keeps the questions of its other checks open: waiting_wip joins the states of the step (rule 3 of ao.card_inbox_in_step).
-- down: ALTER TABLE ao.cards DROP COLUMN wip_back;
-- down: DELETE FROM ao.schema_version WHERE version=775;

SET search_path = ao;

ALTER TABLE cards ADD COLUMN wip_back boolean NOT NULL DEFAULT false;
COMMENT ON COLUMN cards.wip_back IS 'the card gave its work-in-progress place up to wait for a person, and takes the next free one first';

CREATE OR REPLACE FUNCTION ao.card_inbox_in_step() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
  IF OLD.state = 'waiting_gate' AND (NEW.state <> 'waiting_gate' OR NEW.engine_node IS DISTINCT FROM OLD.engine_node
      OR NEW.placement_seq <> OLD.placement_seq OR NEW.gate_seq <> OLD.gate_seq) THEN
    WITH c AS (UPDATE ao.inbox_items SET status='archived', resolved_at=now(), unread=false, answer='withdrawn'
               WHERE card_id=NEW.id AND kind='approval' AND status='open' RETURNING from_actor)
    INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary)
      SELECT from_actor,'gate','gate.withdrawn',NEW.project_id,NEW.id,'approval request closed: the card is no longer at that gate' FROM c;
  END IF;
  IF OLD.state = 'blocked' AND NEW.state <> 'blocked' THEN
    WITH c AS (UPDATE ao.inbox_items SET status='archived', resolved_at=now(), unread=false, answer='withdrawn'
               WHERE card_id=NEW.id AND kind='failure' AND status='open' RETURNING from_actor)
    INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary)
      SELECT from_actor,'card','inbox.closed',NEW.project_id,NEW.id,'failure notice closed: the card is no longer blocked' FROM c;
    WITH c AS (UPDATE ao.inbox_items SET status='archived', resolved_at=now(), unread=false, answer='withdrawn'
               WHERE card_id=NEW.id AND kind='decision' AND status='open'
                 AND decision_id IN (SELECT id FROM ao.decisions WHERE kind='engine') RETURNING from_actor)
    INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary)
      SELECT from_actor,'card','inbox.closed',NEW.project_id,NEW.id,'question closed: the card is no longer blocked' FROM c;
    UPDATE ao.decisions SET status='superseded' WHERE card_id=NEW.id AND kind='engine' AND status='waiting';
  END IF;
  IF OLD.state IN ('starting','running','waiting_owner','waiting_wip') AND NOT (NEW.state IN ('starting','running','waiting_owner','waiting_wip') AND NEW.engine_node IS NOT DISTINCT FROM OLD.engine_node
      AND NEW.placement_seq = OLD.placement_seq) THEN
    WITH c AS (UPDATE ao.inbox_items SET status='archived', resolved_at=now(), unread=false, answer='withdrawn'
               WHERE card_id=NEW.id AND kind='question' AND status='open' RETURNING from_actor)
    INSERT INTO ao.history(actor_id,kind,action,project_id,card_id,summary)
      SELECT from_actor,'card','inbox.closed',NEW.project_id,NEW.id,'agent question closed: the card is no longer waiting for that answer' FROM c;
  END IF;
  RETURN NEW;
END $$;
