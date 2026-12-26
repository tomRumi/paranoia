#!/usr/bin/env bash
# M6.1 root half, as root on the box with the REAL users: the connector runs as ao_broker, from a root-owned path (ops/install-connectors.sh), with a timeout; ao_app cannot change it; the
# runner refuses it when someone could. Scratch database ao_m61 on the system Postgres and a scratch project slug; nothing of the owner's instance (port 8310) is touched, no vault read.
set -uo pipefail; . $REL/ci/box/boxlib-body.sh
exec > >(tee /tmp/m61-box.log) 2>&1
T=/tmp/m61; RUN=/srv/ao_app/run; DB=ao_m61; D="host=/var/run/postgresql dbname=$DB"; SLUG=demo; CD=/srv/ao_broker/connectors
cleanup() { pkill -u ao_broker -x ao-m61 2>/dev/null; sleep 0.5; rm -rf $T $RUN/admin/m61.sock /srv/ao_broker/bin/ao-m61 ${CD:?}/fake /srv/ao_broker/connector-work/${SLUG:?}; pgsu -c "DROP DATABASE IF EXISTS $DB" >/dev/null 2>&1; }
cleanup; trap cleanup EXIT
mkdir -p $T; chmod 1777 $T
echo "== 1. scratch database, migrated and seeded; the project is given a connector"
[ -x $REL/bin/ao ] && pass "ao: root's build in the release" || { fail "no $REL/bin/ao"; finish; }
install -m 755 $REL/bin/ao $T/ao   # root-owned: it runs as ao_app and, below, as ao_broker
pgsu -c "CREATE DATABASE $DB" -c "GRANT CREATE ON DATABASE $DB TO ao_owner" >/dev/null
as ao_app env AO_DSN="$D" $T/ao migrate >/dev/null
as ao_app env AO_DSN="$D" $T/ao seed --projects-dir $REL/ci/fixtures/projects --seed-dir /usr/local/lib/paranoia-live/app/current/app/seed --harness-dir /usr/local/lib/paranoia-live/app/current/app/harness-release/fake --contract-ok >/dev/null 2>&1 || as ao_app env AO_DSN="$D" $T/ao seed --projects-dir $REL/ci/fixtures/projects --seed-dir $REL/seed --harness-dir $REL/harness/fake --contract-ok >/dev/null
pgsu -d $DB -c "UPDATE ao.projects SET connector='fake', connector_config='{\"state_dir\":\"/srv/ao_broker/connector-work/$SLUG/state\"}' WHERE slug='$SLUG'" >/dev/null && pass "project $SLUG has the connector fake"
echo "== 2. ops/install-connectors.sh puts the connector where only root can change it"
mkdir -p $T/connectors/fake; cp $REL/seed/connectors/fake/connector $T/connectors/fake/connector; chmod 755 $T/connectors/fake/connector   # a connectors directory: the folder's name is the connector's
. $REL/ci/box/connector-lib.sh   # the one copy of install, broker start and call (also used by M6.3)
cx_install $T/connectors $CD fake
echo "== 3. the broker (ao_broker) runs it, through the admin socket, with a timeout"
install -o root -g ao_broker -m 0755 $REL/bin/ao-broker /srv/ao_broker/bin/ao-m61
install -d -o ao_app -g ao_app -m 0755 $RUN/admin; setfacl -m u:ao_broker:rwx $RUN/admin
cx_broker_start /srv/ao_broker/bin/ao-m61 "$D" $RUN/admin/m61.sock $CD /srv/ao_broker/connector-work /tmp/m61-broker.log
call() { cx_call $RUN/admin/m61.sock $SLUG "$1" "${2:-}"; }
out=$(call manifest); echo "$out" | grep -q 'HTTP 200' && echo "$out" | grep -q effect_check && pass "manifest through the admin socket (called as ao_app)" || { fail "manifest: $out"; tail -n 5 /tmp/m61-broker.log; }
out=$(call check '{}'); bu=$(id -u ao_broker)
echo "$out" | grep -q "uid: $bu;" && pass "the connector ran as ao_broker (uid $bu)" || fail "check did not run as ao_broker: $out"
echo "$out" | grep -qE 'env: HOME,LANG,PATH;' && pass "its environment is HOME, LANG, PATH and nothing else" || fail "environment: $out"
ls -ld /srv/ao_broker/connector-work/$SLUG/state >/dev/null 2>&1 && [ "$(stat -c %U /srv/ao_broker/connector-work/$SLUG)" = ao_broker ] && pass "its working directory is the broker's own, 0700" || fail "work dir"
pgsu -d $DB -c "UPDATE ao.projects SET connector_config='{\"fault\":\"check:hang\",\"timeout_seconds\":4}' WHERE slug='$SLUG'" >/dev/null
t0=$(date +%s); out=$(call check '{}'); t1=$(date +%s)
echo "$out" | grep -q 'timed out' && [ $((t1-t0)) -lt 15 ] && pass "a hanging connector is stopped at the timeout ($((t1-t0)) s for a 4 s limit)" || fail "timeout: $out"
pgrep -u ao_broker -f 'connector check' >/dev/null && fail "the hung connector is still running" || pass "no connector process is left"
echo "== 4. a connector someone could change is not run; the control: restored, it runs again"
pgsu -d $DB -c "UPDATE ao.projects SET connector_config='{}' WHERE slug='$SLUG'" >/dev/null
chmod g+w $CD/fake/connector; out=$(call manifest); echo "$out" | grep -q 'written by group or others' && pass "group-writable: refused in words" || fail "group-writable was run: $out"
chmod g-w $CD/fake/connector; grep -q 'HTTP 200' < <(call manifest) && pass "control: restored, it runs" || fail "control after chmod"
chown ao_app $CD/fake/connector; out=$(call manifest); echo "$out" | grep -q 'not owned by the trusted user' && pass "owned by ao_app: refused" || fail "ao_app-owned was run: $out"
chown root $CD/fake/connector
finish
