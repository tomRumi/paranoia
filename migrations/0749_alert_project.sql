-- compat: additive
-- 0749: an alert names the project it is about (alerts.project_id; a card's alert names the card's project; NULL: about the box), so archiving or deleting a project closes its alerts.
-- No foreign key, as ao.history has none: a closed alert keeps saying whose it was after the project is gone, and a project id is never used again. The binary before this one never
-- names the column: a rollback of the binaries alone is safe.
-- The alerts an earlier version left behind are closed here, once. Only here is a key's text read: deputy-check:<card> and deputy-check-slot:<slug> are the two keys that belonged to a
-- project. A card or project made after the alert opened is not the one it was about (a prefix or slug used again).
-- down: ALTER TABLE ao.alerts DROP COLUMN project_id;
-- down: DELETE FROM ao.schema_version WHERE version=749;
SET search_path = ao;

ALTER TABLE alerts ADD COLUMN project_id bigint;
COMMENT ON COLUMN alerts.project_id IS 'the project the alert is about (a card''s alert: the card''s project); NULL: about the box';

UPDATE alerts a SET project_id=p.id FROM cards c JOIN projects p ON p.id=c.project_id
	WHERE a.resolved_at IS NULL AND a.key='deputy-check:'||p.prefix||'-'||c.no AND c.created_at<=a.opened_at;
UPDATE alerts a SET project_id=p.id FROM projects p
	WHERE a.resolved_at IS NULL AND a.key='deputy-check-slot:'||p.slug AND p.created_at<=a.opened_at;

WITH closed AS (
	UPDATE alerts a SET resolved_at=now(), resolved_by='system', resolve_note='its project is archived or gone (migration 0749)'
	WHERE a.resolved_at IS NULL AND (starts_with(a.key, 'deputy-check:') OR starts_with(a.key, 'deputy-check-slot:'))
		AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.id=a.project_id AND p.archived_at IS NULL)
	RETURNING 1)
INSERT INTO history(actor_id, kind, action, summary, link)
	SELECT (SELECT id FROM actors WHERE kind='system' ORDER BY id LIMIT 1), 'infra', 'alert.resolved',
		'closed '||count(*)||' open alert(s) left behind by projects that are archived or gone', '/health'
	FROM closed HAVING count(*)>0;
