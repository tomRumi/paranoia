# ops/versions.sh : whole versions of one install, sourced by ops/deploy.sh and ops/settle.sh after pins.txt, instance.sh and outcome.sh (the caller sets R, the new release).
#   $LIVE/versions/<commit>-<time>/   one version: app/ (programs, scripts, seed, harness trees), broker/ (program, connectors), etc/ (app.env, broker.env), units/, hms. Root-owned,
#                                     complete (.complete) before the database is migrated, never written again
#   $LIVE/current                     the one link to the version in use, replaced by one rename; the units and settings files name paths below it
#   $LIVE/mark                        written before an update's first change, removed once it is over: its two versions, its backup, the schema and the harness rows before.
#                                     An update that dies leaves it, and go_back puts the previous version back from it (a failed step, a stop signal, the settle unit).
CUR=$LIVE/current VERS=$LIVE/versions MARK=$LIVE/mark
LOCK_MIGRATE=727001   # pkg/db: the advisory lock `ao migrate` holds
NOT_BACK= MARK_VOID=

cur_name() { local t; t=$(readlink "$CUR" 2>/dev/null || true); echo "${t##*/}"; }
boot_id() { cat /proc/sys/kernel/random/boot_id 2>/dev/null || true; }
pid_start() { sed 's/.*) //' "/proc/$1/stat" 2>/dev/null | awk '{print $20}'; }
# link_to <target> <name>: the name is replaced by one rename, whatever it was before (a file or a link)
link_to() { rm -rf "$2.new"; ln -sT "$1" "$2.new" && mv -fT "$2.new" "$2"; }

mk() { jq -r ".$1 // empty" "$MARK" 2>/dev/null; }
# mark_set <jq filter> [jq args...]
mark_set() { local f=$1; shift; jq "$@" "$f" "$MARK" > "$MARK.new" && sync "$MARK.new" && mv -f "$MARK.new" "$MARK"; }
mark_step() { [ ! -f "$MARK" ] || mark_set '.step=$s' --arg s "$1"; }
# mark_write <old> <new> <old_rev> <new_rev> <dump> <v0>: never over another one
mark_write() {
  local rows
  rows=$(apg -c "select coalesce(json_agg(h), '[]') from ao.harness_versions h" 2>/dev/null || echo '[]')
  jq -n --argjson pid $$ --arg ps "$(pid_start $$)" --arg boot "$(boot_id)" --arg old "$1" --arg new "$2" --arg or "$3" --arg nr "$4" --arg dump "$5" --argjson v0 "$6" --arg at "$(date -u +%FT%TZ)" --slurpfile rows <(printf '%s' "${rows:-[]}") \
    '{pid:$pid, pstart:$ps, boot:$boot, old:$old, new:$new, old_rev:$or, new_rev:$nr, dump:$dump, v0:$v0, at:$at, step:"starting", harness:($rows[0] // [])}' > "$MARK.new" || return 1
  sync "$MARK.new"; ln -T "$MARK.new" "$MARK" || { echo "deploy: $MARK exists: another update's mark is not overwritten"; return 1; }
  rm -f "$MARK.new"; sync
}
# mark_mine: the mark is there and this process wrote it
mark_mine() { [ -f "$MARK" ] && [ "$(mk pid)" = $$ ] && [ "$(mk pstart)" = "$(pid_start $$)" ] && [ "$(mk boot)" = "$(boot_id)" ]; }
# mark_claim: this process settles the mark. 1: its owner still runs (an update at work)
mark_claim() {
  local p rc=0
  exec 7>"$LIVE/settle.lock"; flock -w 60 7 || return 1
  p=$(mk pid)
  if [ -n "$p" ] && [ "$p" != $$ ] && [ "$(mk boot)" = "$(boot_id)" ] && [ "$(pid_start "$p")" = "$(mk pstart)" ]; then rc=1
  else mark_set '.pid=$p | .pstart=$s | .boot=$b' --argjson p $$ --arg s "$(pid_start $$)" --arg b "$(boot_id)"; fi
  flock -u 7; exec 7>&-; return $rc
}

# ---------- laying a version out ----------
ver_new() { # <rev>: V = a new, empty version directory (the same release again gets a new one)
  local base n=1
  install -d -m 0755 "$LIVE" "$VERS"
  base=$1-$(date -u +%Y%m%dT%H%M%S); V=$VERS/$base
  while ! mkdir "$V" 2>/dev/null; do n=$((n+1)); [ $n -lt 50 ] || return 1; V=$VERS/$base-$n; done
  mkdir -p "$V"/app/bin "$V"/app/harness "$V"/app/seed "$V"/broker/bin "$V"/broker/connectors "$V"/etc "$V"/units
}
# (harness trees keep their modes, which their recorded hash covers)
# copy_tree <from> <to>: a tree of another version is linked, not copied (no version is ever written again)
copy_tree() { mkdir -p "${2%/*}"; case $1 in "$VERS"/*) cp -al "$1" "$2";; *) cp -a "$1" "$2";; esac; }
# harness_carry <name> <version> <path> <version dir>: a recorded tree comes into the version dir. The row is the app's to write, so its path counts only when it is, as written and with
# no link in it, a tree of another version or one below the app's harness directory; the latter is read as the app's account. A tree that others may write (or that holds more than
# files, directories and links) is not carried: its record stays as it was
harness_carry() {
  local n=$1 v=$2 p=$3 to=$4/app/harness/$1/$2 re='^[A-Za-z0-9_][A-Za-z0-9._+-]*$' real from= rel bad
  [[ $n =~ $re && $v =~ $re ]] && [ -n "$p" ] && [ -d "$p" ] && [ ! -e "$to" ] || return 0
  real=$(realpath -e -- "$p") || return 0
  rel=${p#"$VERS"/}
  if [ "$rel" != "$p" ] && [ "$real" = "$(realpath -e -- "$VERS")/$rel" ] && [[ $rel =~ ^[^/]+/app/harness(-release)?/[^/] ]]; then from=version; fi
  rel=${p#"$APP_HOME"/harness/}
  if [ "$rel" != "$p" ] && [ "$real" = "$(realpath -e -- "$APP_HOME")/harness/$rel" ]; then from=app; fi
  [ -n "$from" ] || { echo "deploy: not carried into the new version: harness $n $v (its recorded path is not a harness tree of this install); its record stays as it was"; return 0; }
  mkdir -p "${to%/*}" || return 1
  if [ $from = version ]; then cp -al "$real" "$to" || return 1
  else mkdir "$to" && sudo -u $APP_U tar -C "$real" -cf - . | tar -C "$to" --no-same-owner -xpf - || return 1; fi
  bad=$(find "$to" \( ! -type d ! -type f ! -type l \) -print -quit; find "$to" \( -type f -perm /6022 -o -type d -perm /022 \) -print -quit)
  [ -z "$bad" ] || { rm -rf "$to"; rmdir "${to%/*}" 2>/dev/null || true; echo "deploy: not carried into the new version: harness $n $v (writable by group or others, or not a plain file: ${bad#"$to"/}); its record stays as it was"; }
}
# ver_harness_rows <version dir>: every recorded harness's tree comes along (a run keeps its row, and a chat resumes with that row's path), unless it holds that name and version already
ver_harness_rows() {
  local n v p
  while IFS= read -r -d '' n && IFS= read -r -d '' v && IFS= read -r -d '' p; do
    harness_carry "$n" "$v" "$p" "$1" || return 1
  done < <(apg -c "select coalesce(json_agg(json_build_array(name, version, path)), '[]') from ao.harness_versions" 2>/dev/null | jq -j '.[][] | (. // "") + "\u0000"' || true)
}
# ver_connectors_keep <from> : a connector installed before and in neither source of this release stays installed
ver_connectors_keep() { local d; for d in "$1"/*; do [ ! -e "$d" ] || [ -e "$V/broker/connectors/${d##*/}" ] || copy_tree "$d" "$V/broker/connectors/${d##*/}" || return 1; done; }
ver_seal() {
  chown -R root:root "$V" && chown -R "root:$BRK_U" "$V/broker/connectors" && chmod 0755 "$V" "$V/app" "$V/app/bin" "$V/broker" "$V/broker/bin" "$V/etc" "$V/units" && chmod 0750 "$V/broker/connectors" \
    && chmod -R go-w "$V/app/bin" "$V/app/seed" "$V/broker" "$V/etc" "$V/units" && echo "$1" > "$V/REVISION" && : > "$V/.complete"
}
# ver_lay_out <env dir> <connector source>: the release $R whole, into V
ver_lay_out() {
  local prevc d v n b
  for b in ao sockfwd; do [ ! -x "$R/bin/$b" ] || install -m 0755 "$R/bin/$b" "$V/app/bin/$b" || return 1; done
  install -m 0755 "$R/ops/skills/skills.sh" "$V/app/bin/skills.sh" && install -m 0755 "$R/ops/git/gitsync.sh" "$V/app/bin/gitsync.sh" && install -m 0755 "$R/ops/config/commit.sh" "$V/app/bin/config-commit.sh" \
    && cp -a "$R/seed/." "$V/app/seed/" || return 1
  if [ -f "$R/harness-trees/PROOFS.json" ]; then
    for d in "$R"/harness-trees/*/*/; do d=${d%/}; v=${d##*/}; n=${d%/*}; n=${n##*/}; copy_tree "$d" "$V/app/harness/$n/$v" || return 1; done
  else
    copy_tree "$R/harness/fake" "$V/app/harness-release/fake" || return 1
  fi
  ver_harness_rows "$V" || return 1
  install -m 0755 "$R/bin/ao-broker" "$V/broker/bin/ao-broker" || return 1
  bash "$R/ops/install-connectors.sh" $TESTMODS "$2" "$V/broker/connectors" $BRK_U || return 1
  # the owner's own connectors, recorded: the nightly backup names one that has gone missing (ops/backup-parts.sh)
  if [ -n "$2" ]; then ( . "$R/ops/backup-parts.sh" && own_connectors "$2" "$R" | record_connectors "$OWN_CONNECTORS" ) || return 1; fi
  prevc=$CUR/broker/connectors; [ -d "$prevc" ] || prevc=$BRK_HOME/connectors
  ver_connectors_keep "$prevc" || return 1
  cp "$1/app.env" "$1/broker.env" "$V/etc/" && chmod 0644 "$V"/etc/*.env || return 1
  render "$R/ops/units/ao.service" > "$V/units/$U_APP.service" && render "$R/ops/units/ao-broker.service" > "$V/units/$U_BRK.service" || return 1
  [ "$MEMORY" != yes ] || [ ! -x "$R/bin/hms" ] || install -m 0755 "$R/bin/hms" "$V/hms" || return 1
}
# ver_convert <old release dir> <old rev>: the version that runs now, laid out from what is installed and the release it came from (an install from before whole versions, or
# one an older release was deployed over). The units then name $CUR; what they run is the same bytes as before. V is that version.
ver_convert() {
  local from=$1 f u b t
  ver_new "$2" || return 1
  # (the app's account owns that directory: its files are read as it, so a link planted there hands out nothing that account cannot read itself)
  for b in ao sockfwd skills.sh gitsync.sh config-commit.sh; do [ ! -f "$APP_HOME/bin/$b" ] || { sudo -u $APP_U cat "$APP_HOME/bin/$b" > "$V/app/bin/$b" && chmod 0755 "$V/app/bin/$b"; } || return 1; done
  cp -a "$from/seed/." "$V/app/seed/" || return 1
  ver_harness_rows "$V" || return 1
  b=$BRK_HOME/bin/ao-broker; [ -e "$b" ] || b=$BRK_HOME/bin/ao
  cp -pL "$b" "$V/broker/bin/ao-broker" || return 1
  [ ! -d "$BRK_HOME/connectors" ] || cp -a "$BRK_HOME/connectors/." "$V/broker/connectors/" || return 1
  for f in app.env broker.env; do
    sed -e "s#=$APP_HOME/bin/\(skills\.sh\|gitsync\.sh\|config-commit\.sh\)\$#=$CUR/app/bin/\1#" "$ETC/$f" > "$V/etc/$f" && chmod 0644 "$V/etc/$f" || return 1
  done
  for u in $U_APP $U_BRK; do
    sed -e "s#^ExecStart=$APP_HOME/bin/#ExecStart=$CUR/app/bin/#" -e "s#^ExecStart=$BRK_HOME/bin/[^ ]*\(.*\)#ExecStart=$CUR/broker/bin/ao-broker\1#" \
        -e "s#^EnvironmentFile=$ETC/#EnvironmentFile=$CUR/etc/#" -e "s#AO_CONNECTOR_DIR=$BRK_HOME/connectors#AO_CONNECTOR_DIR=$CUR/broker/connectors#" \
        -e "s#^\[Unit\]\$#[Unit]\nRequires=paranoia-settle${N:+-$N}.service\nAfter=paranoia-settle${N:+-$N}.service#" "$UNITDIR/$u.service" > "$V/units/$u.service" || return 1
  done
  [ ! -f "$ROOTBIN/hms" ] || cp -pL "$ROOTBIN/hms" "$V/hms" || return 1
  ver_seal "$2" || return 1
  settle_unit || return 1
  link_to "versions/${V##*/}" "$CUR" && link_paths && ver_units "$V" || return 1
  # the recorded harness rows now name the trees of this version
  for t in "$V"/app/harness/*/*/; do [ ! -d "$t" ] || [ -z "$(pgsu "select 1 from pg_tables where schemaname='ao' and tablename='harness_versions'" -d $DB)" ] || harness_repoint "${t%/}" || return 1; done
}
harness_repoint() { local v=${1##*/} n=${1%/*}; n=${n##*/}
  printf '%s\n' "update ao.harness_versions set path = :'p' where name = :'n' and version = :'v'" | apg -v p="$1" -v n="$n" -v v="$v" -f -; }
# settle_unit: the unit that runs before the app and the broker whenever they start, and the script it runs
settle_unit() {
  install -d -m 0755 "$LIVE"
  printf '# written by ops/deploy.sh: the settle step of the release that wrote the latest mark (ops/settle.sh)\nexport AO_INST=%q\nexec bash %q "$@"\n' "$N" "$R/ops/settle.sh" > "$LIVE/settle.sh.new" && mv -f "$LIVE/settle.sh.new" "$LIVE/settle.sh" || return 1
  put_unit "$R/ops/units/paranoia-settle.service" "paranoia-settle${N:+-$N}.service" || true
}
ver_units() { local u; for u in $U_APP $U_BRK; do cp "$1/units/$u.service" "$UNITDIR/$u.service.new" || return 1; if put_new "$UNITDIR/$u.service" 0644; then echo "deploy: $UNITDIR/$u.service rendered anew"; fi; done; systemctl daemon-reload; }
# link_paths: the paths the install had before whole versions lead into the current one
link_paths() {
  local b app=0
  # (the five below the app's home are written as its account; one that fails there does not keep root's own links from following)
  for b in ao sockfwd skills.sh gitsync.sh config-commit.sh; do
    [ ! -e "$CUR/app/bin/$b" ] || as_app sh -c 'rm -rf "$2.new"; ln -sT "$1" "$2.new" && mv -fT "$2.new" "$2"' sh "$CUR/app/bin/$b" "$APP_HOME/bin/$b" || app=1
  done
  link_to "$CUR/broker/bin/ao-broker" "$BRK_HOME/bin/ao-broker" && link_to "$CUR/etc/app.env" "$ETC/app.env" && link_to "$CUR/etc/broker.env" "$ETC/broker.env" || return 1
  if [ -f "$CUR/hms" ]; then install -d -m 0755 "$ROOTBIN" && link_to "$CUR/hms" "$ROOTBIN/hms"
  elif [ -L "$ROOTBIN/hms" ] && [ ! -e "$ROOTBIN/hms" ]; then rm -f "$ROOTBIN/hms"; fi
  [ $app = 0 ] || { echo "deploy: the links in $APP_HOME/bin could not be written as $APP_U: a link, or a folder of another owner, is in the way"; return 1; }
}
ver_switch() { # <version name>
  local old; old=$(cur_name)
  sync; link_to "versions/$1" "$CUR" && sync || return 1
  [ -z "$old" ] || [ "$old" = "$1" ] || echo "$old" > "$LIVE/previous"
}
# what a restart of the broker must not cut: live runs, and calls the owner confirmed with Do it that are still being done (they are no run); a row a dead app left behind stops
# counting after a day. ops/autodeploy.sh, which sources nothing, holds the same text.
LIVE_SQL="select (select count(*) from ao.runs where status in ('starting','running')) + (select count(*) from ao.proposals where status='running' and decided_at > now() - interval '1 day')"
# ver_clean: the current and the previous version stay; older ones go only when no run is live (a warm container or a broker left running may hold one)
ver_clean() {
  local d keep prev live
  keep=$(cur_name); prev=$(cat "$LIVE/previous" 2>/dev/null || true)
  live=$(apg -c "select count(*) from ao.runs where status in ('starting','running')" 2>/dev/null || echo 1)
  [ "$live" = 0 ] || return 0
  for d in "$VERS"/*; do
    [ -d "$d" ] && [ "${d##*/}" != "$keep" ] && [ "${d##*/}" != "$prev" ] || continue
    # a tree a current row names stays (a harness that was not renewed)
    [ -z "$(apg -c "select 1 from ao.harness_versions where is_current and path like '$d/%' limit 1" 2>/dev/null || true)" ] || continue
    rm -rf "$d" && echo "deploy: removed the old version ${d##*/}"
  done
}

# ---------- health (LLD 5.1 step 5) ----------
# healthy = /healthz answers ok and db, the revision expected, the schema the binary has (or ahead of it only by additive migrations, which the binary states) and, unless the app
# runs no engine (AO_ENGINE=0), an engine loop younger than 60 s (the watchdog's limit). Polled every 2 s for up to 60 s.
healthy() {
  local body="" i noeng=false
  [ "$(sed -n 's/^AO_ENGINE=//p' "$ETC/app.env" 2>/dev/null)" != 0 ] || noeng=true
  for ((i = 0; i < 60; i += 2)); do
    body=$(curl -s -m 2 "http://127.0.0.1:$APP_PORT/healthz" || true)
    if jq -e --arg r "$1" --argjson noeng $noeng '.ok == true and .db == true and .revision == $r and (.schema == .binary_schema or (.schema > .binary_schema and (.schema_ahead_additive // 0) > 0))
        and ($noeng or (.engine.loop_age_s // 1e9) < 60)' <<<"$body" >/dev/null 2>&1; then echo "deploy: healthy: $body"; return 0; fi
    sleep 2
  done
  UNHEALTHY=$1
  echo "deploy: NOT healthy after 60 s. Expected revision $1; the last /healthz answer: ${body:-none (no answer on 127.0.0.1:$APP_PORT)}"; return 1
}
# record_deployed <rev>: what runs, as root's own record (/var/lib/paranoia/deployed.<app's user>), the only one an update reads. $APP_HOME/REVISION is a copy for releases from
# before this rule, written by the app's account; that it cannot be written changes nothing.
record_deployed() { install -d -m 0755 $STATE; printf '%s\n' "$1" > $STATE/deployed.$APP_U.new && mv -f $STATE/deployed.$APP_U.new $STATE/deployed.$APP_U || return 1
  as_app sh -c 'rm -f "$1/REVISION.new" && printf "%s\n" "$2" > "$1/REVISION.new" && mv -fT "$1/REVISION.new" "$1/REVISION"' sh "$APP_HOME" "$1" \
    || echo "deploy: the app's own copy of the record (REVISION in its home) could not be written; root's record is written"; }

# ---------- the way back ----------
# harness_restore: the rows that existed before say again what they said; a row added since stays, not current where an old one was
harness_restore() {
  [ -n "$(pgsu "select 1 from pg_tables where schemaname='ao' and tablename='harness_versions'" -d $DB)" ] || return 0
  [ "$(jq '.harness | length' "$MARK")" != 0 ] || return 0
  # the rows are data on COPY's input (one JSON line, its backslashes doubled), never part of a statement: what they hold is the app's to write
  { printf 'create temporary table h(j jsonb) on commit drop;\ncopy h from stdin;\n'
    jq -c .harness "$MARK" | sed 's/\\/\\\\/g'; printf '\\.\n'
    printf 'update ao.harness_versions set is_current = false where is_current and name in (select r.name from h, jsonb_populate_recordset(null::ao.harness_versions, h.j) r where r.is_current);\n'
    printf 'update ao.harness_versions t set path = o.path, tree_sha256 = o.tree_sha256, is_current = o.is_current, contract_ok_at = o.contract_ok_at, proof = o.proof\n  from h, jsonb_populate_recordset(null::ao.harness_versions, h.j) o where t.id = o.id;\n'
  } | apg -1 -f - >/dev/null
}
not_back() { NOT_BACK="${NOT_BACK:+$NOT_BACK, }$1"; echo "deploy: not put back: $1"; }
# only a service that is running is stopped: one that is starting waits for the settle unit, and stays queued
stop_running() { local u; for u in $U_APP $U_BRK; do ! systemctl is-active --quiet $u.service || systemctl stop $u.service; done; }
# restore_db: a migration the previous program cannot read was applied, so the database goes back to the update's backup (owner ruling 2026-11-14: no failure waits for a
# person). Once: the mark keeps that it was done. 1: the database is as the new release left it.
restore_db() {
  local nonadd dump v0 at sql v1
  v0=$(mk v0); dump=$(mk dump); at=$(backup_time "$dump")
  if [ "$(mk restored)" = true ]; then DB_WORDS="The database was restored from this update's backup of ${at:-$dump}: what was written after that time (cards, runs, settings) is gone."; return 0; fi
  # an update that died while `ao migrate` ran: its transaction is waited for
  pgsu "select pg_advisory_lock($LOCK_MIGRATE); select pg_advisory_unlock($LOCK_MIGRATE)" -d $DB >/dev/null || { DB_WORDS="The database did not answer: nothing was read from it or restored."; return 1; }
  nonadd=$(apg -c "select coalesce(string_agg(version::text, ', ' order by version), '') from ao.schema_version where version > ${v0:-0} and compat <> 'additive'" 2>/dev/null) || nonadd="unknown (the database did not answer)"
  # the restore was started and what it undoes is gone: it committed, and the process died before noting it
  if [ -z "$nonadd" ] && [ "$(mk restoring)" = true ]; then
    mark_set '.restored=true'; DB_WORDS="The database was restored from this update's backup of ${at:-$dump}: what was written after that time (cards, runs, settings) is gone."; return 0
  fi
  if [ -z "$nonadd" ]; then
    v1=$(apg -c "select coalesce(max(version),0) from ao.schema_version" 2>/dev/null || echo '?')
    DB_WORDS="The data stays: no migration that the previous program cannot read was applied."
    echo "deploy: this update applied no migration the previous binary cannot read (none, or only additive ones above $v0; the schema is at $v1), so the data stays."; return 0
  fi
  echo "deploy: this update applied migrations the previous binary cannot read (not additive: $nonadd): restoring by itself this update's backup ${dump:-none}."
  DB_WORDS="The database restore from the backup of ${at:-this update} FAILED: the database is as the new release left it."
  [ -n "$dump" ] && [ -s "$dump" ] || { DB_WORDS="There is no backup to restore: the database is as the new release left it."; return 1; }
  stop_running
  sql=$(mktemp); { echo "SELECT pg_advisory_xact_lock($LOCK_MIGRATE);"; echo 'DROP SCHEMA ao CASCADE;'; pg_restore -f - "$dump"; } > "$sql" || { echo "deploy: pg_restore could not read $dump"; : > "$sql"; }   # whole, or not at all: a cut stream would commit half
  mark_set '.restoring=true'
  if [ -s "$sql" ] && sudo -u postgres psql -p $PG_PORT -d $DB -1 -q -v ON_ERROR_STOP=1 -f - < "$sql" > /dev/null; then
    rm -f "$sql"; echo "deploy: database restored from $dump"; mark_set '.restored=true'
    DB_WORDS="The database was restored from this update's backup of ${at:-$dump}: what was written after that time (cards, runs, settings) is gone."; return 0
  fi
  rm -f "$sql"; echo "deploy: the database restore from $dump FAILED (the transaction left the database as it was)"; return 1
}
# put_back: database (only after a breaking migration), the current link, harness rows, units, the old paths. 0: all of them; 1: not the database or rows (the mark stays)
put_back() {
  local old=$1 rc=0
  restore_db || { rc=1; not_back "the database"; }
  ver_switch "$old" || { not_back "the version link"; return 1; }
  [ $rc = 1 ] && [ "$(mk restored)" != true ] || harness_restore || { rc=1; not_back "the harness records"; }
  ver_units "$CUR" || not_back "the system units"
  link_paths || not_back "the links at the old paths"
  if [ ! -f "$CUR/hms" ] && [ -e "$ROOTBIN/hms" ]; then rm -f "$ROOTBIN/hms"; systemctl disable --now $U_HMS.service >/dev/null 2>&1 || not_back "the memory service"; systemctl disable --now $U_HMS-curate.socket >/dev/null 2>&1 || true; fi
  return $rc
}
# mark_usable: the install still is what the mark describes. Else (an older release was deployed over it, say) it is set aside and nothing is restored.
mark_usable() {
  local c; c=$(cur_name)
  if on_layout && { [ "$c" = "$(mk old)" ] || [ "$c" = "$(mk new)" ]; } && [ -f "$VERS/$(mk old)/.complete" ]; then return 0; fi
  MARK_VOID=$MARK.void-$(date -u +%Y%m%dT%H%M%S); mv -f "$MARK" "$MARK_VOID"
  echo "deploy: the mark of an interrupted update no longer describes this install (another release was deployed over it): set aside as $MARK_VOID, nothing restored"
  return 1
}
# quiet_step <name of the part> <prefix> <command...>: the output is said after the command, so that a reader that is gone does not make the part look failed
quiet_step() { local what=$1 pre=$2 out rc=0; shift 2; out=$("$@" 2>&1) || rc=$?; [ -z "$out" ] || sed "s/^/deploy: $pre: /" <<<"$out"; [ $rc = 0 ] || not_back "$what"; }
restart_said() { if systemctl restart $1.service; then echo "deploy: restarted $1.service"; else not_back "$1.service did not start"; fi; }
# old_parts <old_rev>: what is not a file of the version is applied again by the previous release's own steps
old_parts() {
  local old_R=$RELEASES/$1
  if [ -f "$old_R/ops/squid/refresh.sh" ]; then
    quiet_step "the egress proxy" squid bash "$old_R/ops/squid/refresh.sh" $APP_U $SQUID_PREFIX $INST_LABEL "$old_R"
    quiet_step "the vault layout" "bao layout" bash "$old_R/ops/openbao/layout.sh"
  else not_back "the egress proxy and the vault layout (the previous release is not at $old_R)"; fi
}
memory_recorded() { MEMORY=$(sed -n 's/^AO_MEMORY=//p' "$MARKER" 2>/dev/null || true); [ -z "$N" ] || MEMORY=yes; }
hms_restart() { if [ -f "$CUR/hms" ] && [ "$MEMORY" = yes ]; then systemctl restart $U_HMS.service || not_back "$U_HMS.service did not start"; fi; }
# go_back: the whole way back, by the update itself (a failed step, a stop signal, the health check), after it (ops/settle.sh full) or by hand. It restarts the services, checks
# their health and sets DONE_WORDS and DB_WORDS for outcome_end. The caller holds the claim on the mark.
go_back() {
  local old old_rev new_rev rc=0 broker
  old=$(mk old) old_rev=$(mk old_rev) new_rev=$(mk new_rev) broker=$(mk broker)
  mark_set '.settling=true'   # a service started meanwhile waits for this: ops/settle.sh
  put_back "$old" || rc=1
  old_parts "$old_rev"
  DONE_WORDS="The previous programs were put back. Scripts, harness trees, connectors, settings files and units are the previous version's too."
  [ -z "$NOT_BACK" ] || DONE_WORDS="The previous version was switched back to, but not put back: $NOT_BACK."
  if [ $rc = 0 ]; then rm -f "$MARK"; else mark_set '.settling=false'; fi
  systemctl reset-failed $U_APP.service $U_BRK.service 2>/dev/null || true
  restart_said $U_APP
  if [ "$broker" = true ] || ! systemctl is-active --quiet $U_BRK.service; then restart_said $U_BRK; fi
  hms_restart
  if healthy "$old_rev"; then echo "deploy: PUT BACK: the update to $new_rev did not finish; revision $old_rev runs again."
  else echo "deploy: PUT BACK, but revision $old_rev is not healthy either: look at journalctl -u $U_APP.service."; fi
  return $rc
}
