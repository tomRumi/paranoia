#!/usr/bin/env bash
# PAR-223 on a real box: what only real systemd shows. As root, on a THROWAWAY instance that runs an earlier release (never production: AO_INST is required).
#   AO_INST=<name> bash ci/box/update-practice.sh <release dir to update to> [<release dir from before whole versions>]
# The update is killed with kill -9 before and after the switch; then the services are started as at a boot, or only the broker, or the app is restarted by systemd itself. A health
# check fails after the switch, and the unit an update runs in is stopped. The reboot is in two halves: the first run ends by naming the command to run once the box is up again.
#   AO_INST=<name> bash ci/box/update-practice.sh --after-reboot <release dir> <revision that must answer>
set -uo pipefail
booted=; [ "${1:-}" != --after-reboot ] || { booted=${3:?the revision that must answer}; set -- "$2"; }
[ -n "${AO_INST:-}" ] && [ -n "${1:-}" ] && [ "$(id -u)" = 0 ] || { sed -n 2,7p "$0"; exit 2; }
new=$(cd "$1" && pwd); older=${2:-}; . "$new/ops/pins.txt"; . "$new/ops/instance.sh"
fails=0; ok() { if eval "$2"; then echo "PASS  $1"; else echo "FAIL  $1"; fails=$((fails+1)); fi; }
rev() { curl -s -m 5 "http://127.0.0.1:$APP_PORT/healthz" | jq -r 'select(.ok and .db) | .revision'; }
waitrev() { local i; for i in $(seq 60); do [ -n "$(rev)" ] && break; sleep 2; done; rev; }
was=${booted:-$(waitrev)}; [ -n "$was" ] && [ "$was" != "$(cat "$new/REVISION")" ] || { echo "the instance must be healthy on an earlier release than $new"; exit 2; }
# killed <label> <shell test of the mark>: update, kill the deploy once the test holds
killed() {
  local log pid; log=$(mktemp); AO_INST=$AO_INST setsid bash "$new/ops/deploy.sh" > "$log" 2>&1 & pid=$!
  while kill -0 $pid 2>/dev/null; do if [ -f "$LIVE/mark" ] && eval "$2"; then kill -9 $pid; break; fi; sleep 0.1; done
  wait $pid 2>/dev/null; echo "-- $1: $log"; ok "$1: the deploy was killed and left its mark" '[ -f "$LIVE/mark" ]'
}
settled() {
  ok "$1: the previous revision answers" '[ "$(waitrev)" = "$was" ]'
  ok "$1: the mark is gone" '[ ! -e "$LIVE/mark" ]'
  ok "$1: app and broker run from the current version" '[ "$(for u in $U_APP $U_BRK; do readlink /proc/$(systemctl show -p MainPID --value $u.service)/exe; done | grep -c "^$(readlink -f "$LIVE/current")/")" = 2 ]'
  systemctl status "paranoia-settle-$AO_INST.service" --no-pager | tail -n 5
}
finish() { [ $fails = 0 ] && echo "ITEM RESULT: ALL PASS" || { echo "ITEM RESULT: $fails FAILED"; exit 1; }; exit 0; }
[ -z "$booted" ] || { settled "after the reboot"; finish; }
before='[ "$(jq -r .step "$LIVE/mark")" = "migrating the database" ]'
after='[ "$(readlink "$LIVE/current")" = "versions/$(jq -r .new "$LIVE/mark")" ]'
killed "before the switch" "$before"; systemctl stop $U_APP.service $U_BRK.service; systemctl start $U_APP.service $U_BRK.service; settled "before the switch"
killed "after the switch" "$after"; systemctl stop $U_APP.service $U_BRK.service; systemctl start $U_APP.service $U_BRK.service; settled "after the switch"
# a migration the previous program cannot read, so the way back restores the database: recorded as applied by this update, and removed again by the restore
killed "after the switch, a breaking migration" "$after"; apg -c "insert into ao.schema_version(version,compat) values (999999,'breaking')"
systemctl stop $U_APP.service $U_BRK.service; systemctl start $U_APP.service $U_BRK.service; settled "breaking migration"
ok "breaking migration: the database is the backup's" '[ -z "$(apg -c "select 1 from ao.schema_version where version=999999")" ]'
killed "after the switch, only the broker starts" "$after"; systemctl stop $U_APP.service $U_BRK.service; systemctl start $U_BRK.service; sleep 20; settled "only the broker starts"
killed "after the switch, then systemd restarts the app" "$after"; kill -9 "$(systemctl show -p MainPID --value $U_APP.service)"; sleep 20; settled "automatic restart"
# the new programs report their own revision, so a release whose REVISION says another one fails its health check after the switch
bad=$(mktemp -d); chmod 0755 "$bad"; cp -a "$new/." "$bad/"; printf '%040d\n' 0 > "$bad/REVISION"
log=$(mktemp); AO_INST=$AO_INST bash "$bad/ops/deploy.sh" > "$log" 2>&1; rc=$?; echo "-- failing health check: $log"
ok "a failing health check: the update exits nonzero and says the previous version runs" '[ $rc != 0 ] && grep -q "PUT BACK" "$log"'; settled "failing health check"; rm -rf "$bad"
unit=paranoia-practice-$AO_INST; systemd-run --unit=$unit --collect --setenv=AO_INST="$AO_INST" /bin/bash "$new/ops/deploy.sh"
while systemctl is-active --quiet $unit; do if [ -f "$LIVE/mark" ] && eval "$after"; then break; fi; sleep 0.1; done
t0=$SECONDS; systemctl stop $unit; t=$((SECONDS - t0)); journalctl -u $unit -n 30 --no-pager
ok "stopping the update's unit: the way back does not wait on itself ($t s)" '[ $t -lt 80 ]'; settled "unit stopped"
if [ -n "$older" ]; then
  AO_INST=$AO_INST bash "$new/ops/deploy.sh" > /dev/null 2>&1; ok "the update is healthy" '[ "$(waitrev)" = "$(cat "$new/REVISION")" ]'
  v=$(readlink -f "$LIVE/current"); sum() { (cd "$v" && find . -type f | sort | xargs sha256sum | sha256sum); }; s=$(sum)
  AO_INST=$AO_INST bash "$older/ops/deploy.sh" > /dev/null 2>&1; ok "the older release over it is healthy" '[ "$(waitrev)" = "$(cat "$older/REVISION")" ]'
  ok "and left the version's files as they were" '[ "$(sum)" = "$s" ]'
else echo "NOT RUN  an older release over the new layout: give its directory"; fi
# last, the reboot (PRACTICE_REBOOT=1): kill after the switch, then boot
if [ -n "${PRACTICE_REBOOT:-}" ] && [ -z "$older" ] && [ $fails = 0 ]; then
  killed "after the switch, before a reboot" "$after"
  echo "once the box is up: AO_INST=$AO_INST bash $new/ci/box/update-practice.sh --after-reboot $new $was"; systemctl reboot; exit 0
fi
echo "NOT RUN  a reboot: PRACTICE_REBOOT=1, without an older release"
finish
