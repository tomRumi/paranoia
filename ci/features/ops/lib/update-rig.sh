# sourced by ci/features/ops/update-*.sh: a stand-in box for the real ops/deploy.sh and ops/install.sh, without root, systemd, podman or the network.
# Real: deploy.sh, install.sh, backup.sh, instance.sh, outcome.sh and Postgres (dump and restore). Stood in: the install's directories (appended to a COPY of instance.sh), sudo,
# systemctl, curl (/healthz answers for the program "restart" last started), id, install -o, chown, and the scripts of parts that are not under test.
# RIG_ACCOUNTS=1 (before rig_new): every writing command is recorded with the account it ran as (accounts.log), the app's account is refused what resolves outside its tree, and a
# command of root's that names a path below it goes into violations. RIG_WATCHDOG=1 (before mkrel): the install has the watchdog, and ops/install-watchdog.sh is the real one.
# A test gets: rig_new, mkrel <name> <digit> [healthy|unhealthy] [hms|nohms] [migration: none|additive|breaking], rig_deploy <name>, rig_install <name>, rig_snapshot, rig_data.
ROOT=$PWD
. ci/lib.sh
if [ -z "${AO_TEST_DSN:-}" ]; then ci/stack need pg >/dev/null 2>&1; export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"; fi
for kv in $AO_TEST_DSN; do case $kv in host=*) export PGHOST=${kv#host=};; user=*) export PGUSER=${kv#user=};; port=*) export PGPORT=${kv#port=};; esac; done
T=$(mktemp -d -p "${GOTMPDIR:-${TMPDIR:-/tmp}}"); RIG_DBS=
rig_end() { local d; for d in $RIG_DBS; do psql -d postgres -qAt -c "DROP DATABASE IF EXISTS $d WITH (FORCE)" >/dev/null 2>&1; done; rm -rf "$T"; }
trap rig_end EXIT

mkstub() { printf '#!/usr/bin/env bash\n%s\n' "$2" > "$1"; chmod +x "$1"; }

# rig_new [name] : an empty box with a database that holds one migration and some rows
rig_new() {
  RIG=$T/box-${1:-$RANDOM}; export RIG; mkdir -p $RIG/{app/bin,app/run,broker/bin,etc,rootbin,state,units,path}
  RIG_DB=ao_upd_$$_${RIG_N:-0}; RIG_N=$((${RIG_N:-0}+1)); RIG_DBS="$RIG_DBS $RIG_DB"; export RIG_DB
  psql -d postgres -qAt -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS $RIG_DB WITH (FORCE)" -c "CREATE DATABASE $RIG_DB" >/dev/null
  psql -d $RIG_DB -qAt -v ON_ERROR_STOP=1 >/dev/null <<'SQL'
CREATE SCHEMA ao;
CREATE TABLE ao.schema_version(version int PRIMARY KEY, compat text NOT NULL); INSERT INTO ao.schema_version VALUES (1,'additive');
CREATE TABLE ao.runs(id int, status text); INSERT INTO ao.runs VALUES (1,'done');
CREATE TABLE ao.proposals(id int, status text, decided_at timestamptz);
CREATE TABLE ao.cards(id int PRIMARY KEY, title text); INSERT INTO ao.cards VALUES (1,'one'),(2,'two');
CREATE TABLE ao.settings(k text PRIMARY KEY, v text); INSERT INTO ao.settings VALUES ('a','b');
SQL
  echo '# no host' > $RIG/etc/never-hosts
  local p=$RIG/path
  # PGAPPNAME: the tests see which account a statement came from. The stand-in runs every account as one user, so it keeps this rule of a box itself: postgres cannot open by path
  # a file that others may not read. RIG_AT_RESTORE=die-before|die-after|start: around the database restore (postgres's psql -1) the way back dies,
  # or the app is started (what that did goes into $RIG/during: the start's status and the revision then running)
  cat > $p/sudo <<'EOF'
#!/usr/bin/env bash
while [ $# -gt 0 ]; do case $1 in -u) export PGAPPNAME="as_$2" RIG_AS="$2"; shift 2;; -H) shift;; *) break;; esac; done
if [ "${PGAPPNAME:-}" = as_postgres ]; then
  for a in "$@"; do
    [[ $a != /* || ! -f $a ]] || (( 8#$(stat -Lc %a "$a") & 4 )) || { echo "$1: error: $a: Permission denied" >&2; exit 1; }
  done
fi
if [ -n "${RIG_AT_RESTORE:-}" ] && [ "${PGAPPNAME:-}" = as_postgres ] && [ "$1" = psql ] && [[ " $* " == *" -1 "* ]]; then
  case $RIG_AT_RESTORE in
    die-before) kill -9 $PPID; exit 1;;
    die-after) "$@"; kill -9 $PPID; exit 1;;
    start) a=0; env -u RIG_AT_RESTORE systemctl start ao.service || a=$?; echo "$a $(sed -n 's/^# rev=//p' $RIG/running 2>/dev/null)" > $RIG/during;;
  esac
fi
case $1 in env) shift; exec env "$@";; bash) exit 0;; esac
exec "$@"
EOF
  chmod +x $p/sudo
  # (env -i clears what the caller had: the account is said again behind it)
  mkstub $p/runuser 'u=$2; shift 2; [ "$1" != -- ] || shift; [ "$1 $2" != "env -i" ] || { shift 2; exec env -i "RIG_AS=$u" "$@"; }; RIG_AS=$u exec "$@"'
  mkstub $p/id 'case "$*" in *ao_ci*) exit 1;; "-u "ao*) echo 990;; "-nG "*) echo "ao_app systemd-journal";; "ao"*) exit 0;; *) exec /usr/bin/id "$@";; esac'
  mkstub $p/install 'a=(); while [ $# -gt 0 ]; do case $1 in -o|-g) shift 2;; *) a+=("$1"); shift;; esac; done; exec /usr/bin/install "${a[@]}"'
  mkstub $p/chown 'exit 0'
  mkstub $p/sleep 'exit 0'
  mkstub $p/rsync 'a=("$@"); s=${a[-2]%/} d=${a[-1]%/}; rm -rf "$d"; mkdir -p "$d"; cp -a "$s/." "$d/"'
  mkstub $p/podman 'exit 0'
  local x; for x in useradd usermod loginctl setfacl ssh-keygen ss tailscale; do mkstub $p/$x 'exit 0'; done
  # ROOT_UNITS: what "restart" starts is what the unit's ExecStart names, links followed; a unit that requires the settle step runs it first and does not start when it fails
  cat > $p/systemctl <<'EOF'
#!/usr/bin/env bash
echo "$*" >> $RIG/systemctl.log; v=$1; shift
[ "${1:-}" != --quiet ] || shift
# a start that leads to a start again, without end, is cut off here and recorded: left alone it takes the machine's processes
export RIG_DEPTH=$((${RIG_DEPTH:-0}+1))
[ $RIG_DEPTH -le 5 ] || { : > $RIG/looped; exit 1; }
start() { # <unit> : ao.service or ao-broker.service
  local f=$RIG/units/$1 bin
  if grep -qs '^Requires=paranoia-settle' $f && ! bash $RIG/live/settle.sh >> $RIG/settle.log 2>&1; then return 1; fi
  bin=$(sed -n 's/^ExecStart=\([^ ]*\).*/\1/p' $f 2>/dev/null); [ -n "$bin" ] || { [ $1 = ao.service ] && bin=$RIG/app/bin/ao || bin=$RIG/broker/bin/ao-broker; }
  if [ $1 = ao.service ]; then
    if [ -z "${RIG_NO_START:-}" ]; then cp -L $bin $RIG/running; else rm -f $RIG/running; fi
  else cp -L $bin $RIG/running-broker; fi
}
case $v in
  restart|start)
    # RIG_KILL_AT=restart: the update dies with the new version switched, at the restart
    [ "${RIG_KILL_AT:-}" != restart ] || [ ! -f $RIG/live/mark ] || [ -f $RIG/killed ] || { : > $RIG/killed; kill -9 $(cat $RIG/pid); exit 1; }
    rc=0; for u in "$@"; do
      # as systemd: a start of a running service does nothing
      if [ $v = start ]; then
        [ $u != ao.service ] || [ ! -f $RIG/running ] || continue
        [ $u != ao-broker.service ] || [ ! -f $RIG/running-broker ] || continue
      fi
      case $u in ao.service|ao-broker.service) start $u || rc=1;; esac
    done
    if [ -f $RIG/queued ]; then mv $RIG/queued $RIG/queued.run; bash $RIG/queued.run >> $RIG/settle.log 2>&1; fi
    exit $rc;;
  stop) for u in "$@"; do [ "$u" != ao.service ] || rm -f $RIG/running; [ "$u" != ao-broker.service ] || rm -f $RIG/running-broker; done;;
  is-active|is-enabled) echo active;;
esac
exit 0
EOF
  chmod +x $p/systemctl
  # systemd-run: the report of the settle step, run once what waited for it has started
  mkstub $p/systemd-run 'while [[ $1 == --* ]]; do shift; done; printf "%q " "$@" > $RIG/queued'
  # /healthz of the program that was started last: its revision, whether it is well, and its schema against the database
  # RIG_SIGNAL_AGAIN: a second Ctrl-C while the last words are being found (they ask what answers)
  mkstub $p/curl '[ -z "${RIG_SIGNAL_AGAIN:-}" ] || [ ! -f $RIG/signalled ] || kill -INT 0
[ -f $RIG/running ] || exit 7
h() { sed -n "s/^# $1=//p" $RIG/running; }
rev=$(h rev); ok=true; [ "$(h healthy)" = 1 ] || ok=false; bin=$(h binschema)
read -r s ahead <<<"$(psql -d $RIG_DB -tAF" " -c "select max(version), count(*) filter (where version > $bin and compat = '"'"'additive'"'"') * (case when count(*) filter (where version > $bin and compat <> '"'"'additive'"'"') = 0 then 1 else 0 end) from ao.schema_version")"
echo "{\"ok\":$ok,\"db\":true,\"revision\":\"$rev\",\"schema\":${s:-0},\"binary_schema\":$bin,\"schema_ahead_additive\":${ahead:-0},\"engine\":{\"loop_age_s\":1}}"'
  export PATH=$RIG/path:${RIG_PATH0:=$PATH}
  [ -z "${RIG_ACCOUNTS:-}" ] || rig_guard
  mkstub $p/pg_restore "[ -z \"\${RIG_RESTORE_FAILS:-}\" ] || { echo 'pg_restore: error: the file is damaged' >&2; exit 1; }; exec $(PATH=$RIG_PATH0 command -v pg_restore) \"\$@\""
}

# rig_guard : in front of every command that writes (RIG_ACCOUNTS)
rig_guard() {
  local c next
  for c in install mkdir ln mv cp rm rmdir touch chmod chown setfacl tee truncate; do
    if [ -x $RIG/path/$c ]; then mv $RIG/path/$c $RIG/path/$c.real; next=$RIG/path/$c.real; else next=$(PATH=$RIG_PATH0 command -v $c) || continue; fi
    { printf '#!/usr/bin/env bash\ncmd=%q next=%q box=%q real=%q\n' $c "$next" $RIG "$(PATH=$RIG_PATH0 realpath $RIG)"; cat <<'EOF'
who=${RIG_AS:-root}
printf '%s %s %s\n' "$who" "$cmd" "$*" >> $box/accounts.log
paths=() dir=
for a in "$@"; do [ "$cmd $a" != "install -d" ] || dir=1; [[ $a != /* ]] || paths+=("$a"); done
# cp, ln and install write their last argument only; what stands before is read (or, of ln, named)
case $cmd-$dir in cp-|ln-|install-) [ ${#paths[@]} = 0 ] || paths=("${paths[-1]}");; esac
for t in ${paths[@]+"${paths[@]}"}; do
  case $who in
    root) [[ $t != "$box/app" && $t != "$box/app"/* ]] || echo "$cmd $t" >> $box/violations;;
    ao_app) case $cmd in rm|rmdir|ln|mv) r=$(realpath -m "${t%/*}")/${t##*/};; *) r=$(realpath -m "$t");; esac
      [[ $r == "$real/app" || $r == "$real/app"/* || $r == /dev/null ]] || { echo "$cmd: $t: Permission denied" >&2; exit 1; };;
  esac
done
exec $next "$@"
EOF
    } > $RIG/path/$c
    PATH=$RIG_PATH0 chmod +x $RIG/path/$c
  done
}

# mkrel <name> <digit> [healthy|unhealthy] [hms|nohms] [none|additive|breaking]
mkrel() {
  local name=$1 d=$2 health=${3:-healthy} hms=${4:-nohms} mig=${5:-none} R=$T/rel-$1 rev h=1 bin=1 s
  rev=$(printf "%040d" 0 | tr 0 "$d"); [ "$health" = healthy ] || h=0
  rm -rf $R; mkdir -p $R/bin $R/migrations $R/seed $R/harness/fake $R/ops
  cp -R ${OPS_FROM:-$ROOT}/ops/. $R/ops/
  cat >> $R/ops/instance.sh <<'EOF'
# ---- the test's box (ci/features/ops/lib/update-rig.sh) ----
APP_HOME=$RIG/app BRK_HOME=$RIG/broker ETC=$RIG/etc ROOTBIN=$RIG/rootbin BACKUP_DIR=$RIG/backup STATE=$RIG/state UNITDIR=$RIG/units DB=$RIG_DB
MARKER=$ETC/instance.env CI_USER="" WATCHDOG=${RIG_WATCHDOG:-} SERVE_PORT="" ACCESS=local TEST_MODULES=no
BAO_ROOT=$RIG/bao LIVE=$RIG/live RELEASES=$RIG/releases
MEMORY=$(sed -n 's/^AO_MEMORY=//p' $MARKER 2>/dev/null || true); MEMORY=${PARANOIA_MEMORY:-${RIG_MEMORY:-${MEMORY:-no}}}
EOF
  # the table is read before the lines above count, so the box this runs on must not answer for the stand-in: a dev box or a server with Paranoia on it has a real /etc/ao_app
  sed -i 's#^  ETC=/etc/ao_app #  ETC=$RIG/clean #' $R/ops/instance.sh; sed -i "s#^compgen -G '/etc/ao_\*/app.env'#compgen -G \"\$RIG/clean/app.env\"#" $R/ops/install.sh
  ! grep -q '^  ETC=/etc/ao_app ' $R/ops/instance.sh && ! grep -q "^compgen -G '/etc/ao_" $R/ops/install.sh || { echo "update-rig: the stand-in would read this box's own /etc"; exit 1; }
  # /etc/subuid is the box's: the stand-in users have no line in it
  sed -i 's/^mkuser \$APP_U .*/:/; s/^\[ -z "\$CI_USER" \] || mkuser .*/:/' $R/ops/install.sh
  # and the steps between the memory service and the app (ntfy, its token in the vault) belong to other parts
  sed -i '/^# ---------- ntfy: its own server/,/^# ---------- the app: binaries/{/^# ---------- the app/!d}' $R/ops/install.sh
  printf 'main_release_or_refuse() { return 0; }\n' > $R/ops/main-only.sh
  printf 'echo "squid: ${RIG_SQUID_SAYS:-ok}"; [ -z "${RIG_SQUID_SAYS:-}" ]\n' > $R/ops/squid/refresh.sh
  for s in config-export-role openbao/layout openbao/bootstrap box install-ntfy install-watchdog install-ci-units install-backup install-boxcheck forgejo/bot; do
    [ "$s-${RIG_WATCHDOG:-}" != install-watchdog-1 ] || continue
    printf 'echo stand-in %s\n' "$s" > $R/ops/$s.sh
    # where a test makes a step stop half way: the vault's layout, and below the export role (after the deploy)
    # "killed": ops/deploy.sh alone dies there, after it swapped the programs (only deploy.sh runs with PARANOIA_DEPLOY_REPLACED set)
    [ $s != openbao/layout ] || printf '[ "${RIG_STOP_AT:-}" != killed ] || ! grep -qa "deploy\\.sh" /proc/$PPID/cmdline || kill -9 $PPID\n' >> $R/ops/$s.sh
    # RIG_SIGNAL: Ctrl-C (INT), a closed terminal (HUP) or a TERM reaches the whole process group, in the deploy (the vault layout) or before it (the bootstrap)
    [ $s != openbao/layout ] || printf '[ -z "${RIG_SIGNAL:-}" ] || ! grep -qa "deploy\\.sh" /proc/$PPID/cmdline || { : > $RIG/signalled; kill -$RIG_SIGNAL 0; }\n' >> $R/ops/$s.sh
    [ $s != openbao/bootstrap ] || printf '[ -z "${RIG_SIGNAL:-}" ] || [ -z "${RIG_SIGNAL_EARLY:-}" ] || kill -$RIG_SIGNAL 0\n' >> $R/ops/$s.sh
    [ $s != openbao/layout ] || printf '[ "${RIG_STOP_AT:-}" != layout ] || [ -f $RIG/stopped ] || { : > $RIG/stopped; echo "layout: the vault did not answer"; exit 1; }\n' >> $R/ops/$s.sh
  done
  printf '[ "${RIG_STOP_AT:-}" != export ] || grep -qa "deploy\\.sh" /proc/$PPID/cmdline || { echo "export role: refused"; exit 1; }\n' >> $R/ops/config-export-role.sh
  cat > $R/ops/memory/install.sh <<'EOF'
R=$(cd "$(dirname "$0")/../.." && pwd); [ -x $R/bin/hms ] || { echo "memory: $R/bin/hms is missing"; exit 1; }; cp $R/bin/hms $RIG/rootbin/hms.new && mv -f $RIG/rootbin/hms.new $RIG/rootbin/hms
EOF
  # the real one wants a source that root owns
  cat > $R/ops/install-connectors.sh <<'EOF'
[ "$1" != --check ] || exit 0
while [[ $1 == --* ]]; do shift; done
mkdir -p "$2"; cp "$(dirname "$0")/../REVISION" "$2/stand-in"
EOF
  [ "$mig" = none ] || bin=2
  [ "$mig" != additive ] || printf -- '-- additive\nCREATE TABLE ao.extra(id int);\n' > $R/migrations/2_additive.sql
  [ "$mig" != breaking ] || printf -- '-- breaking\nALTER TABLE ao.cards RENAME COLUMN title TO name;\nDELETE FROM ao.cards WHERE id = 2;\nDROP TABLE ao.settings;\n' > $R/migrations/2_breaking.sql
  cat > $R/bin/ao <<EOF
#!/usr/bin/env bash
# rev=$rev
# healthy=$h
# binschema=$bin
[ "\${RIG_KILL_AT:-}" != template ] || [ "\$1" != image ] || kill -9 \$(cat \$RIG/pid)
[ "\$1" = migrate ] || exit 0
# RIG_KILL_AT=migrate: the update dies alone while this migration goes on (it says when it has ended)
[ "\${RIG_KILL_AT:-}" != migrate ] || { kill -9 \$(cat \$RIG/pid); /bin/sleep \${RIG_MIGRATE_SECS:-4} >/dev/null 2>&1; }
for f in $R/migrations/*.sql; do
  [ -e "\$f" ] || continue; v=\${f##*/}; v=\${v%%_*}; c=\${f##*_}; c=\${c%.sql}
  [ -n "\$(psql -d \$RIG_DB -tAc "select 1 from ao.schema_version where version=\$v")" ] || psql -d \$RIG_DB -q -1 -v ON_ERROR_STOP=1 -f "\$f" -c "INSERT INTO ao.schema_version VALUES (\$v,'\$c')" || exit 1
done
EOF
  printf '#!/bin/sh\n# broker %s\n' "$rev" > $R/bin/ao-broker; printf '#!/bin/sh\n' > $R/bin/sockfwd; chmod +x $R/bin/*
  [ "$hms" != hms ] || { printf '#!/bin/sh\n# hms %s\n' "$rev" > $R/bin/hms; chmod +x $R/bin/hms; }
  echo "$rev" > $R/seed/revision; echo "$rev" > $R/harness/fake/revision
  echo "$rev" > $R/REVISION; echo "9.$d.0" > $R/RELEASE_VERSION
}
rev_of() { cat $T/rel-$1/REVISION; }

# rig_receive <name> : the release is where ops/release-recv.sh keeps it, under its commit
rig_receive() { mkdir -p $RIG/releases; ln -sfn $T/rel-$1 $RIG/releases/$(rev_of $1); }
# rig_deploy <name> : the release's own ops/deploy.sh, as the box runs it. Output in $OUT, status in $RC; DUMP_GAP: two backups in one second would refuse the second
rig_deploy() { rig_receive $1; /bin/sleep 1.1; RC=0; OUT=$(AO_DEPLOY_TEST_LOCKDIR=$RIG/lock bash -c 'echo $$ > "$RIG/pid"; exec bash "$0"' $T/rel-$1/ops/deploy.sh 2>&1) || RC=$?; }
rig_install() { rig_receive $1; /bin/sleep 1.1; RC=0; OUT=$(AO_DEPLOY_TEST_LOCKDIR=$RIG/lock bash $T/rel-$1/ops/install.sh "${@:2}" 2>&1) || RC=$?; }
status_field() { jq -r ".$1" $RIG/state/deploy/status.json 2>/dev/null; }
# the installed files: programs, scripts, trees, connectors, settings files and units, each with its bytes (backups, the status and the logs are not the install)
rig_snapshot() { (cd $RIG && { find app broker etc units rootbin state/deployed.* \( -type f -o -type l \) ! -path 'app/run/*' ! -path 'app/builds/*' 2>/dev/null | sort | xargs -r sha256sum; readlink live/current; }); }
# every table of the schema with its columns and rows
rig_data() {
  local t; for t in $(psql -d $RIG_DB -tAc "select tablename from pg_tables where schemaname='ao' order by 1"); do
    echo "== $t"; psql -d $RIG_DB -tAc "select string_agg(column_name, ',' order by ordinal_position) from information_schema.columns where table_schema='ao' and table_name='$t'"
    psql -d $RIG_DB -tAc "select * from ao.$t order by 1"
  done
}
# rig_signalled <command line> : the command in a process group of its own, as a terminal starts it, so that RIG_SIGNAL reaches it and every child, not the test
rig_signalled() { /bin/sleep 1.1; RC=0; OUT=$(AO_DEPLOY_TEST_LOCKDIR=$RIG/lock env --default-signal=INT,HUP,TERM,PIPE setsid -w bash -c "$1" 2>&1) || RC=$?; }
said() { sed -n 's/^deploy: //p' <<<"$OUT" | tail -n 1; }
show() { sed 's/^/      /' <<<"$OUT" | tail -n ${1:-15}; }
