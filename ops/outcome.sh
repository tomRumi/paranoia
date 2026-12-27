# sourced by ops/deploy.sh: how a deploy ended, found by looking (what answers, what the database is), in one sentence group that the terminal and the Update Paranoia page both show.
# The caller keeps: CHANGED (empty until the first change), STEP (what is being done), MIXED (set once files of the release are being put in place), WHY (of a refusal), DONE_WORDS
# and DB_WORDS (what a way back did), UNHEALTHY (a revision whose health check failed), NOTES, rev, prevrev, v0.
# ops/install.sh sources it too on an upgrade by hand: REPLACED names the release's parts it has put in place before ops/deploy.sh, which gets them as PARANOIA_DEPLOY_REPLACED.
CHANGED= STEP="checking the release and this install" MIXED= WHY= DONE_WORDS= DB_WORDS= UNHEALTHY= NOTES= rev= prevrev= v0=
REPLACED=${PARANOIA_DEPLOY_REPLACED:-}; [ -z "$REPLACED" ] || CHANGED=1
# note <text>: said, and kept for the deploy's status (ops/autodeploy.sh passes PARANOIA_DEPLOY_NOTES)
note() { echo "deploy: $*"; keep "$*"; }
keep() { NOTES="$NOTES $*"; [ -z "${PARANOIA_DEPLOY_NOTES:-}" ] || echo "$*" >> "$PARANOIA_DEPLOY_NOTES"; }
# refuse <reason>: a stop before any change; the caller exits 3. Said once, by outcome_end.
refuse() { WHY=$1; [ -n "$REPLACED" ] || keep "nothing was deployed; $1"; }
# stop_reason: the last line a failed step said (stdin), without bash's "<file>: line N:" prefix: the reason the page shows
stop_reason() { grep -v '^RESULT ' | sed '/^$/d' | tail -n 1 | sed -E 's/^[^ :]+: line [0-9]+: //; s/^squid: //'; }
# backup_time <dump>: the time in a backup's name, as a person reads it
backup_time() { sed -nE 's/^.*ao-([0-9]{4})([0-9]{2})([0-9]{2})T([0-9]{2})([0-9]{2})([0-9]{2})Z\.dump$/\1-\2-\3 \4:\5:\6 UTC/p' <<<"$1"; }
# answering: the revision that answers on this install's port now, and whether it is healthy
answering() {
  local body r
  body=$(curl -s -m 2 "http://127.0.0.1:$APP_PORT/healthz" || true); r=$(jq -r '.revision // empty' <<<"$body" 2>/dev/null || true)
  if [ -z "$r" ]; then echo "Nothing answers on 127.0.0.1:$APP_PORT (journalctl -u $U_APP.service)."
  elif [ "$r" != "$UNHEALTHY" ] && jq -e '.ok == true and .db == true' <<<"$body" >/dev/null 2>&1; then echo "Revision ${r:0:7} answers, healthy."
  else echo "Revision ${r:0:7} answers but is not healthy (journalctl -u $U_APP.service)."; fi
}
# outcome_end <exit status>: the words of this ending, printed, written to PARANOIA_DEPLOY_OUTCOME (ops/autodeploy.sh) and, of production, to the page's status file.
# Sets END_RC: a failure before the first change is 3, and only such a one.
outcome_end() {
  local rc=$1 who text now state=failed v1
  END_RC=$rc; [ "$rc" = 0 ] || [ -n "$CHANGED" ] || END_RC=3
  [ "$END_RC" != 3 ] || [ -z "$CHANGED" ] || END_RC=1   # a refusal of ops/deploy.sh after ops/install.sh had replaced parts
  who="release ${rev:0:7}"; [ -z "$MAIN_ONLY" ] || who="main ${rev:0:7}"; who="$who ($(head -n 1 "$R/RELEASE_VERSION" 2>/dev/null || echo '?'))"
  who=${PARANOIA_DEPLOY_WHAT:-$who}   # an update from GitHub names the release it was asked for (ops/autodeploy-github.sh)
  case $END_RC in
    0) state=deployed; text="$who runs on ${N:-production}, healthy.$NOTES";;
    4) state=deployed; text="$who runs on ${N:-production}, but:${NOTES:- a part of it did not follow}";;
    3) now=$(answering); [ -z "$prevrev" ] || [ "$now" != "Revision ${prevrev:0:7} answers, healthy." ] || now="${prevrev:0:7} runs on, unchanged."
       text="$who: nothing was deployed; ${WHY:-a step before any change failed, while $STEP (exit $rc)}. $now";;
    *) if [ -z "$DB_WORDS" ] && [ -n "$v0" ]; then v1=$(apg -c "select coalesce(max(version),0) from ao.schema_version" 2>/dev/null || echo unknown)
         [ "$v1" = "$v0" ] || DB_WORDS="The database was migrated (schema $v0 to $v1) and not put back."; fi
       if [ -z "$DONE_WORDS" ]; then
         if [ -n "$MIXED" ]; then DONE_WORDS="Nothing was put back: files of the previous and the new release are mixed."
         elif [ -n "$REPLACED" ]; then DONE_WORDS="The app's programs are still the previous ones."
         else DONE_WORDS="The programs and files on disk are still the previous ones."; fi
       fi
       text="$who failed its deploy while $STEP${WHY:+: $WHY}. $DONE_WORDS${DB_WORDS:+ $DB_WORDS}${REPLACED:+ ops/install.sh had already started putting these parts of this release in place, and they stay: $REPLACED.} $(answering)$NOTES";;
  esac
  echo "deploy: $text"
  [ -z "${PARANOIA_DEPLOY_OUTCOME:-}" ] || printf '%s\n' "$text" > "$PARANOIA_DEPLOY_OUTCOME"
  [ -n "$MAIN_ONLY" ] || return 0
  write_status "$STATE/deploy" "$state" "$text" "$rev" "$(head -n 1 "$R/RELEASE_VERSION" 2>/dev/null || true)"
}
# write_status <dir> <state> <text> [rev version]: the Update Paranoia page's status.json, written whole, then renamed (the directory is root's)
write_status() {
  local f
  install -d -m 0755 "$1" && f=$(mktemp "$1/.status.XXXXXX") || return 0
  jq -n --arg s "$2" --arg x "$3" --arg r "${4:-}" --arg v "${5:-}" --arg at "$(date -u +%FT%TZ)" '{state:$s, text:$x, at:$at, rev:$r, version:$v}' > "$f" && chmod 0644 "$f" && mv -f "$f" "$1/status.json"
}
