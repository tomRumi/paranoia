#!/usr/bin/env bash
# ops/settle.sh [full|report] : finishes what an interrupted update left (ops/versions.sh, $LIVE/mark), as root. $LIVE/settle.sh runs the script of the release that wrote the mark.
#   (no argument)  paranoia-settle.service, before the app and the broker start: the previous version's files, database and harness rows are put back; nothing is started or
#                  checked here. It exits 1, and they do not start, when that cannot be done. While the update that wrote the mark runs, it does nothing.
#   full           the whole way back with restart and health check: at the end of the autodeploy units, after ops/install.sh, or by hand
#   report         after the services started again: checks them and says how the update ended
# Without a mark it does nothing.
set -euo pipefail
R=$(cd "$(dirname "$0")/.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"; . "$R/ops/outcome.sh"; . "$R/ops/versions.sh"
MODE=${1:-partial}
# the words are those of the update that did not finish
load() { rev=$(mk new_rev) prevrev=$(mk old_rev) v0=$(mk v0) CHANGED=1 STEP=$(mk step); R_WORDS=$RELEASES/$rev; [ -f "$R_WORDS/RELEASE_VERSION" ] || R_WORDS=$R; }
said() { local R=$R_WORDS; outcome_end 1; }
report() {
  local f=$LIVE/settled.json live pid exe old
  [ -f "$f" ] && [ ! -f "$MARK" ] || exit 0
  rev=$(jq -r .new_rev "$f") prevrev=$(jq -r .old_rev "$f") STEP=$(jq -r .step "$f") DB_WORDS=$(jq -r .db_words "$f") CHANGED=1 old=$(jq -r .old "$f")
  R_WORDS=$RELEASES/$rev; [ -f "$R_WORDS/RELEASE_VERSION" ] || R_WORDS=$R
  mv "$f" "$f.reporting"; f=$f.reporting   # taken before anything starts: a start below runs the settle step, which would queue this report again while the file is there
  DONE_WORDS="It stopped without a last word; the previous version was put back before the app started again, with its scripts, harness trees, connectors, settings files and units."
  # the settle step stopped a running app when only the broker was starting: nothing else starts it again (a start of a running or starting unit does nothing)
  systemctl start $U_APP.service || NOTES=" $U_APP.service did not start."
  NOT_BACK=$(jq -r '.not_back // empty' "$f"); memory_recorded
  old_parts "$prevrev"
  hms_restart
  [ -z "$NOT_BACK" ] || DONE_WORDS="It stopped without a last word; the previous version was put back before the app started again, but not put back: $NOT_BACK."
  if healthy "$prevrev"; then :; fi
  if ! systemctl is-active --quiet $U_BRK.service; then systemctl restart $U_BRK.service || NOTES="$NOTES $U_BRK.service did not start."
  else
    pid=$(systemctl show -p MainPID --value $U_BRK.service 2>/dev/null || true); exe=$(readlink "/proc/${pid:-0}/exe" 2>/dev/null || true)
    if [[ $exe == "$VERS"/* && $exe != "$VERS/$old"/* ]]; then
      live=$(apg -c "select count(*) from ao.runs where status in ('starting','running')" 2>/dev/null || echo 1)
      if [ "$live" = 0 ]; then systemctl restart $U_BRK.service || NOTES="$NOTES $U_BRK.service did not start."
      else NOTES="$NOTES $U_BRK.service still runs the other version: $live live run(s) would lose their sockets; restart it when they are done."; fi
    fi
  fi
  said; rm -f "$f"
}
if [ "$MODE" = report ]; then report; exit 0; fi
if [ ! -f "$MARK" ]; then [ "$MODE" != partial ] || [ ! -f "$LIVE/settled.json" ] || systemd-run --unit=paranoia-settled${N:+-$N} --collect --no-block /bin/bash "$LIVE/settle.sh" report >/dev/null 2>&1 || true; exit 0; fi
if ! mark_claim; then
  # a version that is half put back is not started (the way back restarts the services itself when it is done)
  [ "$MODE" != partial ] || [ "$(mk settling)" != true ] || { echo "settle: the previous version is being put back: the app is not started until that is done"; exit 1; }
  echo "settle: the update that wrote $MARK runs; nothing to do"; exit 0
fi
mark_usable || exit 0
load
if [ "$MODE" = full ]; then
  memory_recorded
  set +e   # a reader of the output that is gone does not keep the status from being written
  rc=0; go_back || rc=$?
  said; exit $rc
fi
echo "settle: the update to $rev stopped while $STEP and did not finish: putting revision $prevrev back before the app starts"
stop_running
if put_back "$(mk old)"; then
  jq --arg w "$DB_WORDS" --arg nb "$NOT_BACK" '{old, old_rev, new_rev, step, db_words:$w, not_back:$nb}' "$MARK" > "$LIVE/settled.json"
  rm -f "$MARK"; echo "settle: revision $prevrev is back in place"
  systemd-run --unit=paranoia-settled${N:+-$N} --collect --no-block /bin/bash "$LIVE/settle.sh" report >/dev/null 2>&1 || echo "settle: the report could not be started: bash $LIVE/settle.sh report"
  exit 0
fi
DONE_WORDS="The previous version could not be put back whole (not put back: $NOT_BACK), so the app is not started. Once the cause is fixed: bash $LIVE/settle.sh full."
said; exit 1
