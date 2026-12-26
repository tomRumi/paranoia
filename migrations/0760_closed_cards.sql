-- compat: additive
-- A card waiting in the Backlog can be closed (PAR-41): a third Backlog list, 'closed'. No new state; a closed card is idle in the Backlog, and the second check makes that
-- hold whatever path would start or move it. Who, when and why are in the card's history (card.closed). Before a rollback run the down lines: an older release reads a
-- closed card as Qualified and cannot start it, and Approve fails at the gate of a parent that has a closed subtask.
-- down: UPDATE ao.cards SET backlog_list='later' WHERE backlog_list='closed';
-- down: ALTER TABLE ao.cards DROP CONSTRAINT cards_closed_is_idle_check;
-- down: ALTER TABLE ao.cards DROP CONSTRAINT cards_backlog_list_check;
-- down: ALTER TABLE ao.cards ADD CONSTRAINT cards_backlog_list_check CHECK (backlog_list = ANY (ARRAY['qualified','later']));
-- down: DELETE FROM ao.schema_version WHERE version=760;
SET search_path = ao;

ALTER TABLE cards DROP CONSTRAINT cards_backlog_list_check;
ALTER TABLE cards ADD CONSTRAINT cards_backlog_list_check CHECK (backlog_list = ANY (ARRAY['qualified','later','closed']));
ALTER TABLE cards ADD CONSTRAINT cards_closed_is_idle_check CHECK (backlog_list <> 'closed' OR (state='idle' AND stage_key='backlog'));
