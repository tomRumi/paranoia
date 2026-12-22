#!/usr/bin/env bash
# M0.2 acceptance, as root on the box. Pins are in front of this script (ci/box/run.sh).
set -uo pipefail; . $REL/ci/box/boxlib-body.sh
. $REL/ops/main-only.sh; main_release_or_refuse $REL "the M0.2 root half (it installs and deploys)" || exit 1
ALL=$(ls $REL/migrations/ | sed -n 's/^0*\([0-9][0-9]*\)_.*\.sql$/\1/p' | sort -n | paste -sd' '); TOP=${ALL##* }   # the versions from the file names (ranges may leave gaps), and the newest
state() { # a dump of what install is responsible for; two runs must give the same text
  { id ao_app ao_broker ao_ci; grep -E '^ao_' /etc/subuid /etc/subgid; getfacl -p /srv/ao_app /srv/ao_app/run 2>/dev/null | grep -v '^# file' ;
    as ao_ci bash -c 'getfacl -p /srv/ao_ci /srv/ao_ci/data 2>/dev/null | grep -v "^# file"; stat -c "%U:%G %a %n" /srv/ao_ci/* 2>/dev/null';   # the CI user's tree, read as that user
    stat -c '%U:%G %a %n' /srv/ao_app/* /srv/ao_broker/* /srv/ao_pg/* /etc/ao_app 2>/dev/null;
    pgsu -c "select rolname, rolcanlogin from pg_roles where rolname like 'ao\\_%' order by 1" -c "select datname from pg_database where datname='agent_orchestrator'" \
      -c "select name,setting from pg_settings where name in ('archive_mode','archive_command')"; /usr/local/lib/paranoia/go/bin/go version; } 2>&1
}
echo "== 1. install runs twice with the same result; the second run restarts nothing"
CIKEY=$(as ao_ci head -n 1 /srv/ao_ci/.ssh/authorized_keys)   # the CI user's own key stays its only key
pid1=$(systemctl show -p MainPID --value postgresql@18-main 2>/dev/null || systemctl show -p MainPID --value postgresql)
r1=$(bash $REL/ops/install.sh "$CIKEY" 2>&1 | grep "^RESULT postgres_restarted="); s1=$(state | sha256sum)
r2=$(bash $REL/ops/install.sh "$CIKEY" 2>&1 | grep "^RESULT postgres_restarted="); s2=$(state | sha256sum)
pid2=$(systemctl show -p MainPID --value postgresql@18-main 2>/dev/null || systemctl show -p MainPID --value postgresql)
echo "run1: $r1 | run2: $r2 | postgres main pid before/after: $pid1/$pid2"
[ "$s1" = "$s2" ] && pass "state dump identical after run 1 and run 2" || fail "state differs between runs"
[ "$r2" = "RESULT postgres_restarted=no" ] && [ "$pid1" = "$pid2" ] && pass "second run did not restart Postgres" || fail "second run restarted Postgres"
echo "== 2. build, deploy, ao migrate as ao_app on the real database (peer auth by socket)"
as ao_ci CI_LOCKED=$CI_LOCKED bash -c "cd $SRC && ci/run.sh" >/tmp/m02-build.log 2>&1 && pass "ci/run.sh builds on the box (ao_ci)" || { fail "build failed"; tail -5 /tmp/m02-build.log; }
bash $REL/ops/deploy.sh > /tmp/m02-deploy.log 2>&1; sed 's/^/   /' /tmp/m02-deploy.log | tail -4
grep -qiE 'no such file|did NOT finish' /tmp/m02-deploy.log && fail "the deploy printed a failure: $(grep -iE 'no such file|did NOT finish' /tmp/m02-deploy.log | head -n 2 | tr '\n' ' ')" || pass "the deploy output has no 'no such file' and no 'seed did NOT finish' (the memory seed found the broker's socket)"
v=$(pgsu -d agent_orchestrator -c "select max(version) from ao.schema_version"); [ "$v" = $TOP ] && pass "ao.schema_version = $TOP on database agent_orchestrator" || fail "schema_version '$v'"
out=$(as ao_app bash -c 'cd /srv/ao_app && ./bin/ao migrate' 2>&1); echo "   second migrate: $out"
[ "$out" = "migrate: applied []" ] && pass "migrate again applies nothing" || fail "migrate again: $out"
echo "== 3. scratch database for destructive and role checks"
pgsu -c "DROP DATABASE IF EXISTS ao_m02" -c "CREATE DATABASE ao_m02" -c "GRANT CREATE ON DATABASE ao_m02 TO ao_owner"
D="host=/var/run/postgresql dbname=ao_m02"
out=$(as ao_app env AO_DSN="$D" bash -c 'cd /srv/ao_app && ./bin/ao migrate' 2>&1); echo "   $out"
[ "$out" = "migrate: applied [$ALL]" ] && pass "ao_app applied all $TOP migrations (DDL, real GRANT lines, engine) on a fresh PG18 database, peer auth, socket" || fail "$out"
echo "   postgres: $(pgsu -c 'select version()')"
pgsu -d ao_m02 -f - < $REL/ci/box/m02-fixture.sql >/dev/null && pass "fixture rows inserted (as superuser)" || fail "fixture"
echo "== 4. table-driven role checks (each in BEGIN..ROLLBACK, as the OS user = DB role)"
n=0; while IFS=$'\t' read -r role exp sql; do
  [ "$role" = role ] && continue; n=$((n+1))
  out=$(cd / && sudo -u "$role" -H psql -d ao_m02 -v ON_ERROR_STOP=1 -qAt -c "BEGIN; SET search_path=ao; $sql; ROLLBACK" 2>&1); rc=$?
  if [ "$exp" = ok ] && [ $rc = 0 ]; then pass "$role may: $sql"
  elif [ "$exp" = deny ] && [ $rc != 0 ] && echo "$out" | grep -qiE 'permission denied|must be owner|append-only'; then pass "$role refused: $sql  [$(echo "$out" | head -1 | cut -c1-70)]"
  else fail "$role expected $exp but rc=$rc: $sql :: $out"; fi
done < $REL/ci/box/m02-roles.tsv
echo "   $n role cases"
echo "== 5. history is append only even for its owner path (trigger) and ao_app"
out=$(cd / && sudo -u postgres psql -d ao_m02 -v ON_ERROR_STOP=1 -qAt -c "SET ROLE ao_owner; UPDATE ao.history SET summary='x'" 2>&1); echo "$out" | grep -q 'append-only' && pass "trigger refuses UPDATE even for the table owner role" || fail "trigger: $out"
echo "== 6. an older binary refuses a newer schema"
O=$(mktemp -d); chmod 755 $O; rsync -a --exclude /bin --exclude /hms-src $REL/ $O/; newest=$(ls $O/migrations/*.sql | sort | tail -n 1); rm -f "$newest"   # the previous binary: this release without its newest migration, built by root
bash $REL/ops/build.sh $O >/dev/null && echo "   built $O/bin/ao without $(basename "$newest")"
out=$(as ao_app env AO_DSN="$D" bash -c "cd /srv/ao_app && $O/bin/ao migrate" 2>&1); rc=$?; rm -rf $O
echo "   old binary: rc=$rc $out"
[ $rc != 0 ] && echo "$out" | grep -q 'newer than this binary' && pass "older binary refuses schema version $TOP (it knows an older top)" || fail "old binary did not refuse"
echo "== 7. a migration that fails halfway rolls back whole"
mkdir -p /tmp/m02-mig && cp $REL/migrations/*.sql /tmp/m02-mig/ && chmod -R a+rX /tmp/m02-mig
BAD=$(printf '%04d' $((TOP+1)))   # one above the newest, so migrate takes it
printf 'CREATE TABLE ao.halfway_a(x int);\nINSERT INTO ao.table_that_does_not_exist VALUES (1);\n' > /tmp/m02-mig/${BAD}_bad.sql; chmod a+r /tmp/m02-mig/${BAD}_bad.sql
out=$(as ao_app env AO_DSN="$D" bash -c 'cd /srv/ao_app && ./bin/ao migrate --dir /tmp/m02-mig' 2>&1); rc=$?
echo "   rc=$rc $out" | head -3
t=$(pgsu -d ao_m02 -c "select to_regclass('ao.halfway_a')"); v=$(pgsu -d ao_m02 -c "select max(version) from ao.schema_version")
[ $rc != 0 ] && [ -z "$t" ] && [ "$v" = $TOP ] && pass "failed migration $BAD rolled back whole: no halfway_a table, version still $TOP" || fail "halfway: rc=$rc table='$t' version=$v"
rm -rf /tmp/m02-mig
echo "== 8. no WAL archive (the nightly backup dumps the databases, ops/nightly-backup.sh); no WAL piles up"
am=$(pgsu -c "show archive_mode"); echo "   archive_mode=$am"
[ "$am" = off ] && pass "archive_mode off" || fail "archive_mode is $am"
pgsu -c "DROP DATABASE IF EXISTS ao_m02" >/dev/null
finish
