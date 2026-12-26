#!/usr/bin/env bash
# ops-backend, PAR-26: an update whose new version fails its health check after a migration the old program cannot read ends on the old version with the old data. The real
# ops/deploy.sh and ops/backup.sh on a real Postgres (real dump, real restore), on the stand-in box of lib/update-rig.sh. Twice in a row, so the way back does not use itself up.
# Run: testdb bash ci/features/ops/update-restore.sh
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/features/ops/lib/update-rig.sh
rig_new restore; mkrel old 1; mkrel new 2 unhealthy nohms breaking
rig_deploy old; [ $RC = 0 ] && pass "the old version is deployed and healthy" || { fail "first deploy: exit $RC"; show; finish; }
before=$(rig_data)
for n in first second; do
  rig_deploy new
  [ $RC = 1 ] && pass "$n update: failed (exit 1)" || { fail "$n update: exit $RC"; show; }
  grep -q 'database restored from' <<<"$OUT" && pass "$n update: the database was restored from its backup" || { fail "$n update: no restore"; show; }
  [ "$(curl -s x | jq -r .revision)" = "$(rev_of old)" ] && cmp -s $RIG/app/bin/ao $T/rel-old/bin/ao && pass "$n update: the old version is current and answers" || fail "$n update: another program runs"
  [ "$(psql -d $RIG_DB -tAc 'select max(version) from ao.schema_version')" = 1 ] && pass "$n update: the old schema version" || fail "$n update: schema version $(psql -d $RIG_DB -tAc 'select max(version) from ao.schema_version')"
  after=$(rig_data); [ "$after" = "$before" ] && pass "$n update: every table has the columns and rows of the backup" || { fail "$n update: the data differs"; diff <(echo "$before") <(echo "$after") | sed 's/^/      /'; }
done
echo "== the same with the restore step taken out of the way back: the checks above must see it"
sed -i 's/if \[ -s "\$sql" \] && sudo -u postgres psql/if false \&\& sudo -u postgres psql/' $T/rel-new/ops/versions.sh
grep -q 'if false && sudo -u postgres psql' $T/rel-new/ops/versions.sh || fail "the restore step was not found, so it was not taken out"
rig_deploy new
after=$(rig_data); [ "$after" != "$before" ] && [ "$(psql -d $RIG_DB -tAc 'select max(version) from ao.schema_version')" = 2 ] && pass "without the restore the database stays migrated, and the data check sees it" || fail "without the restore the checks still pass"
finish
