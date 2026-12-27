#!/usr/bin/env bash
# ops-backend, PAR-220: an update believes only root's own record of what runs and only whole backups, and writes nothing through a link planted in the app's home. The real
# ops/deploy.sh, ops/install.sh, ops/install-watchdog.sh, ops/backup.sh and ops/release-recv.sh on a real Postgres, on the stand-in box of lib/update-rig.sh. The stand-in runs every
# account as one user: it records the account of each writing command and refuses the app's account what resolves outside its home, as a box's file modes would (ci/box runs real users).
# Run: testdb bash ci/features/ops/update-trust.sh
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/features/ops/lib/update-rig.sh
umask 022
export RIG_WATCHDOG=1; RIG_ACCOUNTS=1
ok() { if eval "$2"; then pass "$1"; else fail "$1"; [ -z "${TRUST_DEBUG:-}" ] || { echo "$OUT" > /state/last.log; cp $RIG/accounts.log /state/acc.log; stat -c "%a %n" $RIG/backup/* $RIG/backup/.[a-z]* 2>/dev/null; }; show "${3:-25}"; [ ! -s $RIG/violations ] || sed 's/^/      as root: /' $RIG/violations; fi; }
runs() { [ "$(curl -s x | jq -r .revision)" = "$(rev_of $1)" ] && [ "$(curl -s x | jq -r .ok)" = true ]; }
fresh() { rig_new "$1"; rig_deploy old; [ $RC = 0 ] || { fail "$1: the first deploy: exit $RC"; show; finish; }
  echo AO_PROFILE=product > $RIG/etc/instance.env; mkdir -p $RIG/etc/bootstrap; }   # what an upgrade by hand reads
rec() { cat $RIG/state/deployed.ao_app 2>/dev/null; }
sha() { sha256sum < "$1" | cut -c1-64; }
newest() { ls $RIG/backup/$1-* 2>/dev/null | tail -n 1; }
mkrel old 1; mkrel good 2; mkrel bad 3 unhealthy; mkrel next 4

echo "== A1. a link planted in the app's home, to a folder outside it"
watchdog() { local rc=0; OUT=$(bash $T/rel-good/ops/install-watchdog.sh 2>&1) || rc=$?; RC=$rc; }
outside_state() { find $1 -printf '%P %y %m %u %g %s\n' | sort; command -v getfacl >/dev/null && getfacl -R -P $1 2>/dev/null; find $1 -type f -exec sha256sum {} + | sort; }
for at in bin builds git seccomp run run/deploy run/admin .config; do
  for how in deploy install watchdog; do
    fresh "a1-${at//\//-}-$how"; out=$T/outside-${at//\//-}-$how; mkdir -m 0700 $out; echo root-only > $out/file; chmod 0600 $out/file
    [ $how != watchdog ] || rm -rf $RIG/app/.config $RIG/app/bin/ao-watchdog
    mkdir -p $RIG/app/$at; command -p mv $RIG/app/$at $RIG/app/$at.was; command -p ln -s $out $RIG/app/$at
    before=$(outside_state $out); : > $RIG/violations
    case $how in deploy) rig_deploy good;; install) rig_install good;; watchdog) watchdog;; esac
    ok "$at, $how: the folder outside is as it was: files, modes, owners" '[ "$(outside_state $out)" = "$before" ]'
    ok "$at, $how: no command of root's named a path below the app's home for writing" '[ ! -s $RIG/violations ]'
    if [ $how = watchdog ]; then
      case $at in bin|.config) ok "$at, watchdog: it stops and says why (exit $RC)" '[ $RC != 0 ] && grep -qE "Permission denied|in the way" <<<"$OUT"';; esac
    else
      ok "$at, $how: ends in words on a healthy version (exit $RC: $(said | cut -c1-110))" '{ { [ $RC = 0 ] && runs good; } || { [ $RC != 0 ] && runs old; }; } && grep -q "^deploy: " <<<"$OUT"'
    fi
  done
done
fresh a1-clean; : > $RIG/violations; rig_deploy good; dep=$RC; rig_install next
ok "without a link: deploy and upgrade are healthy, the watchdog is there, and root wrote nothing below the app's home" '[ $dep = 0 ] && [ $RC = 0 ] && runs next && [ -x $RIG/app/bin/ao-watchdog ] && [ -f $RIG/app/.config/systemd/user/ao-watchdog.timer ] && [ ! -s $RIG/violations ]'
ok "and the recording sees the writes: the app's account made the links and the folders" 'grep -q "^ao_app ln " $RIG/accounts.log && grep -q "^ao_app install .*/app/git" $RIG/accounts.log && grep -q "^ao_app install .*ao-watchdog" $RIG/accounts.log'

fresh a1-early; command -p mv $RIG/app/bin $RIG/app/bin.was; mkdir -m 0700 $T/outside-early; command -p ln -s $T/outside-early $RIG/app/bin; data=$(rig_data); rig_deploy good
ok "a link on bin is seen before anything changes: exit 3, the database as it was" '[ $RC = 3 ] && [ "$(rig_data)" = "$data" ] && runs old'
fresh a1-links; command -p rm $RIG/broker/bin/ao-broker; command -p mv $RIG/path/ln $RIG/path/ln.guard
mkstub $RIG/path/ln "[[ \${!#} != */app/bin/*.new ]] || exit 1; exec $RIG/path/ln.guard \"\$@\""
rig_deploy good
ok "the app's links cannot be written: said in words, and root's own links follow all the same" 'grep -q "the links in .* could not be written" <<<"$OUT" && [ -L $RIG/broker/bin/ao-broker ] && [ -e $RIG/broker/bin/ao-broker ]'

echo "== A2. the app's copy of the record is deleted, or names another commit"
for c in deleted another; do
  fresh a2-$c
  if [ $c = deleted ]; then command -p rm $RIG/app/REVISION; else printf '%040d\n' 0 > $RIG/app/REVISION; fi
  rig_deploy bad
  ok "$c: the update backed up, with the revision root recorded" '[ "$(cat "$(newest REVISION)" 2>/dev/null)" = "$(rev_of old)" ]'
  ok "$c: unhealthy, so the previous version runs and is healthy, and the words say so: $(said | cut -c1-120)" '[ $RC = 1 ] && runs old && grep -q "Revision 1111111 answers, healthy" <<<"$(said)"'
done

echo "== A3. a backup that fails or is stopped leaves no file under the four names"
# pg_dump and cat of the current app program write half of their output, then do what RIG_DUMP / RIG_COPY says to the backup ($PPID), or to its process group
half='case $1 in fail) exit 1;; term) kill -TERM $PPID;; int) kill -INT $PPID;; hup) kill -HUP $PPID;; kill9) kill -9 $PPID;; group) kill -TERM 0;; wait) : > $RIG/waiting; while [ ! -e $RIG/go ]; do /bin/sleep 0.1; done;; esac'
a3() { fresh "$1"; mkstub $RIG/path/pg_dump "[ -n \"\${RIG_DUMP:-}\" ] || exec $(PATH=$RIG_PATH0 command -v pg_dump) \"\$@\"; printf half; set -- \$RIG_DUMP; $half"
  mkstub $RIG/path/cat "[[ -n \${RIG_COPY:-} && \$1 == */current/app/bin/ao ]] || exec $(PATH=$RIG_PATH0 command -v cat) \"\$@\"; printf half; set -- \$RIG_COPY; $half"; }
# the names carry the clock, to the second; every a3 box starts without a backup, so the four names are counted whatever their time
# the runner of CI starts a suite in the background, where bash leaves INT ignored and no trap can take it back: the backup starts with INT as from a login
backup() { RC=0; /bin/sleep 1.1; OUT=$(env --default-signal=INT setsid -w bash $T/rel-old/ops/backup.sh 2>&1) || RC=$?; }
named() { find $RIG/backup -maxdepth 1 \( -name 'ao-*' -o -name 'REVISION-*' \) 2>/dev/null | wc -l; }
parts() { find $RIG/backup -maxdepth 1 -name '.part-*' | wc -l; }
for where in DUMP COPY; do
  for c in fail term int hup group kill9; do
    a3 a3-$where-$c
    export RIG_$where=$c; backup; unset RIG_$where
    ok "$where, $c: exit $RC, none of the four names" '[ $RC != 0 ] && [ "$(named)" = 0 ]'
    [ $c = kill9 ] || ok "$where, $c: and its own folder is gone" '[ "$(parts)" = 0 ]'
    backup
    ok "$where, $c: the next backup succeeds, four files mode 600, the leftovers removed" '[ $RC = 0 ] && [ "$(named)" = 4 ] && [ "$(parts)" = 0 ] && [ "$(stat -c %a $RIG/backup/[aR]* | sort -u)" = 600 ]'
  done
done
a3 a3-two; (RIG_DUMP=wait bash $T/rel-old/ops/backup.sh > $RIG/first.log 2>&1; echo $? > $RIG/first.rc) &
for _ in $(seq 100); do [ -e $RIG/waiting ] && break; /bin/sleep 0.1; done
backup
ok "a second backup meanwhile succeeds and leaves the folder of the one still at work" '[ -e $RIG/waiting ] && [ $RC = 0 ] && [ "$(parts)" = 1 ] && [ "$(named)" = 4 ]'
: > $RIG/go; wait
ok "the first one then finishes whole" '[ "$(cat $RIG/first.rc)" = 0 ] && [ "$(named)" = 8 ] && [ "$(parts)" = 0 ]'
a3 a3-link; mkdir -p $RIG/backup; mkstub $RIG/path/ln "case \${!#} in */ao-broker-bin-*) exit 1;; esac; exec $RIG/path/ln.guard \"\$@\""
command -p cp $RIG/path/ln $RIG/path/ln.stop; command -p rm $RIG/path/ln; command -p ln -s "$(PATH=$RIG_PATH0 command -v ln)" $RIG/path/ln.guard; command -p cp $RIG/path/ln.stop $RIG/path/ln
backup
ok "a name that cannot be given: the run removes the names it gave and its folder" '[ $RC = 1 ] && [ "$(named)" = 0 ] && [ "$(parts)" = 0 ]'

echo "== A4. the app's programs are deleted, or are links to a file only root may read"
for c in deleted linked; do
  fresh a4-$c; old_app=$(sha $RIG/live/current/app/bin/ao) old_brk=$(sha $RIG/live/current/broker/bin/ao-broker)
  echo secret > $T/secret-$c; chmod 000 $T/secret-$c
  command -p rm $RIG/app/bin/ao; [ $c = deleted ] || command -p ln -s $T/secret-$c $RIG/app/bin/ao
  rig_deploy good
  ok "$c: the update succeeds (exit $RC) and its backup holds the programs of the version that ran" '[ $RC = 0 ] && runs good && [ "$(sha "$(newest ao-app-bin)")" = $old_app ] && [ "$(sha "$(newest ao-broker-bin)")" = $old_brk ]'
done

echo "== A4b. an older release was deployed over whole versions: its units run the old paths, its files lie over the links"
fresh a4b; sed -i "s#^ExecStart=$RIG/live/current/.*#ExecStart=$RIG/app/bin/ao serve#" $RIG/units/ao.service
command -p rm $RIG/app/bin/ao $RIG/broker/bin/ao-broker; echo older-app > $RIG/app/bin/ao; echo older-broker > $RIG/broker/bin/ao-broker
RC=0; OUT=$(bash $T/rel-old/ops/backup.sh 2>&1) || RC=$?
ok "the backup holds the programs that run, not those of root's current version" '[ $RC = 0 ] && [ "$(cat "$(newest ao-app-bin)")" = older-app ] && [ "$(cat "$(newest ao-broker-bin)")" = older-broker ]'
command -p rm $RIG/state/deployed.ao_app; hex=$(printf 'a%.0s' {1..40})
for answer in "$hex" '$(reboot)'; do
  printf '#!/bin/sh\ncat <<"E"\n{"revision":"%s"}\nE\n' "$answer" > $RIG/path/curl
  RC=0; OUT=$(bash $T/rel-old/ops/backup.sh 2>&1) || RC=$?
  if [ "$answer" = "$hex" ]; then ok "no record, no whole version that runs: the command names what /healthz answers" '[ $RC = 1 ] && grep -qF "echo '"'"'$hex'"'"' | sudo" <<<"$OUT" && grep -qF "never passed a health check" <<<"$OUT"'
  else ok "and an answer that is no commit is not put into the command" '[ $RC = 1 ] && ! grep -qF reboot <<<"$OUT" && grep -qF "<the 40-character commit that runs>" <<<"$OUT"'; fi
done

echo "== A5. no record"
rig_new a5-first; rig_deploy old
ok "no record and no REVISION: a first deploy, healthy, nothing to back up, and root records it" '[ $RC = 0 ] && runs old && [ -z "$(newest ao-app-bin)" ] && [ "$(rec)" = "$(rev_of old)" ]'
for how in deploy install; do
  fresh a5-$how; command -p rm $RIG/state/deployed.ao_app; snap=$(rig_snapshot) data=$(rig_data); : > $RIG/violations
  rig_$how good
  cmd=$(grep -o "echo '[0-9a-f]\{40\}' | sudo install -D -m 0644 /dev/stdin [^ ]*" <<<"$OUT" | head -n 1)
  ok "$how: a REVISION and no record stops before any change (exit $RC)" '[ $RC != 0 ] && [ "$(rig_snapshot)" = "$snap" ] && [ "$(rig_data)" = "$data" ] && runs old && [ -z "$(newest ao-app-bin)" ]'
  ok "$how: it names the missing record and the one command, with the commit of root's current version" '[[ $OUT == *"$RIG/state/deployed.ao_app"* && $cmd == *"$(rev_of old)"* ]]'
  eval "$cmd"; rig_$how good
  ok "$how: after that command the update runs, with its backup" '[ $RC = 0 ] && runs good && [ "$(cat "$(newest REVISION)")" = "$(rev_of old)" ] && [ "$(rec)" = "$(rev_of good)" ]'
done

echo "== the older releases that are kept go by root's records"
C=$T/recv; mkdir -p $C/path $C/tar/bin $C/var $C/etc/ao_x $C/srv/ao_x/app $C/srv/ao_app
sed -e "s#/usr/local/lib#$C/lib#g" -e "s#/srv/#$C/srv/#g" -e "s#/etc/ao_\*#$C/etc/ao_*#g" -e "s#/var/lib/paranoia#$C/var#g" -e 's/! -user root -o//' ops/release-recv.sh > $C/recv.sh
printf '#!/bin/sh\nfor a; do d=$a; done; mkdir -p "$d"\n' > $C/path/install; chmod +x $C/path/install
r() { printf "$1%.0s" {1..40}; }
recv() { for i in 1 2 3 4; do command -p mkdir -p $C/lib/paranoia/$(r $i); command -p touch -d "2026-01-0$i" $C/lib/paranoia/$(r $i)/RELEASE; done
  command -p rm -rf $C/lib/paranoia/$(r 5); echo hi > $C/tar/bin/ao; (cd $C/tar/bin && sha256sum ao > SHA256SUMS); r 5 > $C/tar/REVISION; tar -C $C/tar -cf $C/r.tar .
  RC=0; OUT=$(PATH=$C/path:$RIG_PATH0 KEEP=1 REV=$(r 5) SHA=$(sha256sum $C/r.tar | cut -d' ' -f1) KIND=main VER=1.0.0 bash $C/recv.sh < $C/r.tar 2>&1) || RC=$?
  left=$(ls $C/lib/paranoia | cut -c1 | tr -d '\n'); }
echo AO_INSTANCE_OF=x > $C/etc/ao_x/instance.env
r 1 > $C/var/deployed.ao_app; r 2 > $C/var/deployed.ao_app_x; r 3 > $C/srv/ao_app/REVISION; r 3 > $C/srv/ao_x/app/REVISION; recv
ok "with records: each install's own record keeps its release, what only the app's copy names goes: $left" '[ $RC = 0 ] && [ "$left" = 1245 ]'
command -p rm $C/var/deployed.ao_app $C/var/deployed.ao_app_x; r 1 > $C/srv/ao_app/REVISION; r 2 > $C/srv/ao_x/app/REVISION; recv
ok "without a record yet: the release the app's copy names is kept: $left" '[ $RC = 0 ] && [ "$left" = 1245 ]'
finish
