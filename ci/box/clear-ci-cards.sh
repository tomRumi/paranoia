#!/usr/bin/env bash
# One-off, as root on the box (ci/box/run.sh clear-ci-cards): remove the cards the machine user ci-tester created on the owner's instance by running browser suites against it (review R11),
# with everything that hangs on them. Run before this, the whole database is dumped to a restore point. Only cards whose creator is the actor 'ci-tester' are touched; the seed's sample cards,
# the owner's cards and every other row stay. Prints counts, never a value of a secret.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh
. $REL/ops/main-only.sh; main_release_or_refuse $REL "clear-ci-cards (it deletes rows of the live instance)" || exit 1
DB=agent_orchestrator; BK=/var/backups/ao; install -d -m 0700 $BK; F=$BK/before-clear-ci-cards-$(date +%Y%m%dT%H%M%S).dump
sudo -u postgres pg_dump -Fc $DB > $F && chmod 600 $F && pass "restore point: $F ($(stat -c %s $F) bytes)" || { fail "dump"; finish; }
n=$(pgsu -d $DB -c "select count(*) from ao.cards c join ao.actors a on a.id=c.created_by where a.name='ci-tester'")
echo "ci-tester cards: $n; all cards: $(pgsu -d $DB -c "select count(*) from ao.cards")"
[ "$n" -gt 0 ] || { pass "nothing to clear"; finish; exit 0; }
# every table that points at cards or runs, found from the catalog, not listed by hand
fk=$(pgsu -d $DB -c "select c.conrelid::regclass||'|'||a.attname||'|'||c.confrelid::regclass from pg_constraint c join pg_attribute a on a.attrelid=c.conrelid and a.attnum=c.conkey[1] where c.contype='f' and c.confrelid in ('ao.cards'::regclass,'ao.runs'::regclass) order by 1")
echo "$fk" | sed 's/^/   fk: /'
sql="BEGIN; SET LOCAL session_replication_role = replica;
CREATE TEMP TABLE v_cards AS SELECT c.id FROM ao.cards c JOIN ao.actors a ON a.id=c.created_by WHERE a.name='ci-tester';
CREATE TEMP TABLE v_runs AS SELECT id FROM ao.runs WHERE card_id IN (SELECT id FROM v_cards);"
while IFS='|' read -r tbl col ref; do [ -n "$tbl" ] || continue
  case "$ref" in ao.runs) src=v_runs;; *) src=v_cards;; esac
  [ "$tbl" = ao.cards ] && [ "$col" = parent_card_id -o "$col" = linked_from_card_id ] && { sql="$sql UPDATE ao.cards SET $col=NULL WHERE $col IN (SELECT id FROM $src);"; continue; }
  case "$tbl" in ao.runs) continue;; esac
  sql="$sql DELETE FROM $tbl WHERE $col IN (SELECT id FROM $src);"
done <<< "$fk"
sql="$sql DELETE FROM ao.runs WHERE id IN (SELECT id FROM v_runs); DELETE FROM ao.cards WHERE id IN (SELECT id FROM v_cards); COMMIT;"
echo "$sql" | pgsu -d $DB >/dev/null && pass "ci-tester's cards and what hung on them are gone" || fail "delete failed (nothing changed: one transaction)"
echo "after: cards $(pgsu -d $DB -c "select count(*) from ao.cards"), ci-tester cards $(pgsu -d $DB -c "select count(*) from ao.cards c join ao.actors a on a.id=c.created_by where a.name='ci-tester'"), history $(pgsu -d $DB -c "select count(*) from ao.history")"
[ "$(pgsu -d $DB -c "select count(*) from ao.cards c join ao.actors a on a.id=c.created_by where a.name='ci-tester'")" = 0 ] && pass "no card of ci-tester is left" || fail "some are left"
finish
