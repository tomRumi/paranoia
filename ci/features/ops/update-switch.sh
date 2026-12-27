#!/usr/bin/env bash
# ops-backend, PAR-223: an update switches whole versions. Stopped by a failing step or a kill -9, before or after the switch, it ends on the previous version: by itself, by the settle
# step that runs before the app starts, or by the next update. The real ops/deploy.sh, ops/settle.sh, ops/versions.sh, ops/memory/attach.sh on a real Postgres, on the stand-in box of
# lib/update-rig.sh (systemd's Requires= is the stand-in's; the real units run only on a box: ci/box). Run: testdb bash ci/features/ops/update-switch.sh
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/features/ops/lib/update-rig.sh
umask 022   # as of a real release (ops/release-build.sh, ops/release-recv.sh): harness trees are copied with their modes, which their proof covers
ok() { if eval "$2"; then pass "$1"; else fail "$1"; show "${3:-25}"; [ ! -s $RIG/settle.log ] || tail -n 12 $RIG/settle.log | sed 's/^/      settle: /'; fi; }
q() { psql -d $RIG_DB -tAc "$1"; }
runs() { [ "$(curl -s x | jq -r .revision)" = "$(rev_of $1)" ]; }
cur() { readlink $RIG/live/current; }
vdir() { echo $RIG/live/$(cur); }
sums() { (cd "$1" && find . -type f | sort | xargs sha256sum); }
start() { rm -f $RIG/running; SRC=0; PATH=$RIG/path:$RIG_PATH0 systemctl restart ao.service ao-broker.service || SRC=$?; [ ! -f $RIG/looped ] || { SRC=99; fail "$RIG: the settle step and its report start each other without end"; }; }   # a boot: what was running is gone
fresh() { rig_new "$1"; rig_deploy old; [ $RC = 0 ] || { fail "$1: the first deploy: exit $RC"; show; finish; }; }
mkrel old 1; mkrel good 2; mkrel bad 3 unhealthy nohms additive; mkrel breaking 4 unhealthy nohms breaking; mkrel add 5 healthy nohms additive; mkrel brk 6 healthy nohms breaking; mkrel next 7; mkrel hms1 8 healthy hms; mkrel hms2 9 healthy hms

echo "== one version: everything in use is below the one link"
fresh layout; rig_deploy good; first=$(cur)
one() {   # everything the install runs or reads resolves into the current version
  local f d; d=$(readlink -f $RIG/live/current)
  for f in app/bin/ao app/bin/sockfwd app/bin/skills.sh app/bin/gitsync.sh app/bin/config-commit.sh broker/bin/ao-broker etc/app.env etc/broker.env; do
    [[ $(readlink -f $RIG/$f) == "$d"/* ]] || { echo "      $f is not in the current version: $(readlink -f $RIG/$f)"; return 1; }
  done
  for f in ao ao-broker; do grep -q "^ExecStart=$RIG/live/current/" $RIG/units/$f.service && grep -q "^EnvironmentFile=$RIG/live/current/etc/" $RIG/units/$f.service && grep -q '^Requires=paranoia-settle.service' $RIG/units/$f.service || return 1; done
  grep -q "AO_CONNECTOR_DIR=$RIG/live/current/broker/connectors" $RIG/units/ao-broker.service && [ -d $d/app/seed ] && [ -d $d/app/harness-release/fake ] && [ -d $d/broker/connectors ] && [ -f $d/.complete ]
}
ok "programs, scripts, seed, harness tree, connectors, settings files and units are one version's" one
ok "nothing in it is writable by group or other, the connectors are 0750" '[ -z "$(find $(vdir) -perm /022 ! -type l)" ] && [ "$(stat -c %a $(vdir)/broker/connectors)" = 750 ]'
ok "no mark stays after a healthy update" '[ ! -e $RIG/live/mark ]'
rig_deploy good
ok "the same release again gets a new version directory" '[ $RC = 0 ] && [ "$(cur)" != "$first" ] && [ -d $RIG/live/$first ]'

echo "== a failed step before the switch, and a failed health check after it"
fresh failed; before=$(cur); snap=$(rig_snapshot); sum=$(sums $(vdir))
RIG_STOP_AT=layout rig_deploy good
ok "failing step before the switch: the previous version is current, unchanged, and runs" '[ $RC = 1 ] && [ "$(cur)" = "$before" ] && [ "$(sums $(vdir))" = "$sum" ] && runs old && [ ! -e $RIG/live/mark ]'
rig_deploy bad
ok "failed health check: the previous version is current and runs, its files as before" '[ $RC = 1 ] && [ "$(cur)" = "$before" ] && [ "$(sums $(vdir))" = "$sum" ] && runs old && one'

echo "== kill -9, then the app starts again (the settle step runs first)"
for c in "killed:add:before the switch" "restart:add:after the switch" "restart:brk:after the switch, a breaking migration"; do
  IFS=: read -r at rel what <<<"$c"; fresh k-$rel-$at; before=$(cur); data=$(rig_data)
  if [ $at = killed ]; then RIG_STOP_AT=killed rig_deploy $rel; else RIG_KILL_AT=$at rig_deploy $rel; fi
  ok "$what: the update was killed and left its mark" '[ $RC = 137 ] && [ -f $RIG/live/mark ]'
  q "insert into ao.cards values (9,'after the stop')" >/dev/null 2>&1 || q "insert into ao.cards(id,name) values (9,'after the stop')" >/dev/null
  start
  ok "$what: the start ran the settle step: the previous version runs, the mark is gone" '[ $SRC = 0 ] && [ "$(cur)" = "$before" ] && runs old && [ ! -e $RIG/live/mark ] && one'
  if [ $rel = add ]; then ok "$what: additive: every row is kept, the one written after the stop too" '[ "$(q "select count(*) from ao.cards")" = 3 ]'
  else ok "$what: breaking: the database is the backup's" '[ "$(rig_data)" = "$data" ]'; fi
  text=$(status_field text)
  ok "$what: the status names the running version, the step and the database: $text" 'grep -q "while " <<<"$text" && grep -q "Revision 1111111 answers, healthy" <<<"$text" && { [ $rel = add ] && grep -q "The data stays" <<<"$text" || grep -qE "restored from this update.s backup of [0-9-]{10} [0-9:]{8} UTC" <<<"$text"; }'
done

echo "== only the broker starts while the app still runs the new release"
fresh broker; before=$(cur); data=$(rig_data); RIG_KILL_AT=restart rig_deploy brk
SRC=0; PATH=$RIG/path:$RIG_PATH0 systemctl restart ao-broker.service || SRC=$?
ok "the settle step put the previous version back, the app runs it again and the database is the backup's: $(status_field text)" '[ $SRC = 0 ] && [ "$(cur)" = "$before" ] && runs old && [ ! -e $RIG/live/mark ] && [ "$(rig_data)" = "$data" ] && grep -q "Revision 1111111 answers, healthy" <<<"$(status_field text)"'

echo "== without a mark the settle step is silent"
fresh silent; st=$(cat $RIG/state/deploy/status.json 2>/dev/null)
said_k=$(for m in partial full report; do bash $RIG/live/settle.sh $m 2>&1 || echo "exit $?"; done)
ok "no words, exit 0, the status file as it was" '[ -z "$said_k" ] && [ "$(cat $RIG/state/deploy/status.json 2>/dev/null)" = "$st" ]'

echo "== kill -9, then the next update"
fresh next; RIG_KILL_AT=restart rig_deploy brk; rig_deploy next
ok "the next update settles the mark first and is healthy" '[ $RC = 0 ] && runs next && [ ! -e $RIG/live/mark ] && [ "$(q "select title from ao.cards where id=2")" = two ]'

echo "== kill -9 after the health check passed"
fresh late; RIG_KILL_AT=template rig_deploy good; after=$(cur); start
ok "the new version stays current" '[ $RC = 137 ] && [ ! -e $RIG/live/mark ] && [ "$(cur)" = "$after" ] && runs good'

echo "== the settle step fails: the app is not started, and the status says why"
fresh stuck; before=$(cur); RIG_KILL_AT=restart rig_deploy brk; RIG_RESTORE_FAILS=1 start; text=$(status_field text)
ok "not started: $text" '[ $SRC != 0 ] && [ ! -e $RIG/running ] && [ -f $RIG/live/mark ] && grep -q "not put back: the database" <<<"$text" && grep -q "settle.sh full" <<<"$text"'
RIG_RESTORE_FAILS=1 rig_deploy next
ok "a new update is refused while it cannot be settled, nothing changed" '[ $RC = 3 ] && [ -f $RIG/live/mark ] && grep -q "settle.sh full" <<<"$OUT"'
start
ok "once the cause is gone the start settles it" '[ $SRC = 0 ] && runs old && [ "$(cur)" = "$before" ] && [ ! -e $RIG/live/mark ]'

echo "== the update alone is killed while the migration runs"
fresh mig; RIG_KILL_AT=migrate rig_deploy add; t0=$SECONDS; rig_deploy next
ok "the next update is not kept out by the orphan's lock, and settles: $((SECONDS - t0)) s" '[ $RC = 0 ] && runs next && ! grep -q "another deploy runs" <<<"$OUT"'

echo "== settle waits while another session holds the migration lock"
fresh wait; RIG_KILL_AT=restart rig_deploy brk
psql -d $RIG_DB -qAt -c "select pg_advisory_lock(727001)" -c "select pg_sleep(5)" >/dev/null & sleep_pid=$!; /bin/sleep 1; t0=$SECONDS; start; wait $sleep_pid
ok "it waited $((SECONDS - t0)) s, then restored" '[ $((SECONDS - t0)) -ge 3 ] && [ $SRC = 0 ] && runs old'

echo "== a mark that no longer describes the install is set aside, and nothing is restored"
fresh void; RIG_KILL_AT=restart rig_deploy brk; sed -i '/paranoia-settle/d; s#/live/current/app/bin/#/app/bin/#' $RIG/units/ao.service
bash $RIG/live/settle.sh > $RIG/settle.log 2>&1; rc=$?
ok "set aside" '[ $rc = 0 ] && [ ! -e $RIG/live/mark ] && ls $RIG/live/mark.void-* >/dev/null && [ "$(q "select max(version) from ao.schema_version")" = 2 ]'

echo "== the harness records go back with the version"
fresh rows; mkdir -p $RIG/app/harness/x/1; echo tree > $RIG/app/harness/x/1/run
q "create table ao.harness_versions(id serial primary key, name text, version text, path text, tree_sha256 text, is_current bool, contract_ok_at timestamptz, proof jsonb); insert into ao.harness_versions(name,version,path,tree_sha256,is_current) values ('x','1','$RIG/app/harness/x/1','h',true)" >/dev/null
rowpath() { q "select path from ao.harness_versions where name='x'"; }
rig_deploy good
ok "the row's tree came into the new version and the row names it" '[ "$(rowpath)" = $(vdir)/app/harness/x/1 ] && [ "$(cat "$(rowpath)/run")" = tree ]'
was=$(rowpath); rig_deploy bad
ok "a failed update leaves the row as it was" '[ $RC = 1 ] && [ "$(rowpath)" = "$was" ]'
rig_deploy good; rig_deploy next; rig_deploy good
ok "three updates on, the tree a current row names is there" '[ -f "$(rowpath)/run" ]'

echo "== harness rows are the app's to write: what they hold stays data, and their paths stay inside the harness trees"
HV="create table ao.harness_versions(id serial primary key, name text, version text, path text, tree_sha256 text, is_current bool, contract_ok_at timestamptz, proof jsonb)"
row() { q "insert into ao.harness_versions(name,version,path,tree_sha256,is_current) values ('$1','$2','$3','h',false)" >/dev/null; }
tree() { mkdir -p "$1"; echo "$2" > "$1/run"; }
rows() { q "select name, version, path, tree_sha256, is_current, proof from ao.harness_versions order by id"; }
fresh inject; tree $RIG/app/harness/x/1 tree; q "$HV" >/dev/null; row x 1 $RIG/app/harness/x/1
q "update ao.harness_versions set tree_sha256 = 'h\$h\$::json); create table public.pwned(); select (\$h\$', proof = '{\"a\":\"\$h\$\", \"b\":\"back\\\\slash \\\\n tab\"}'" >/dev/null
q "create table public.who(a text); create function public.note() returns trigger language plpgsql as \$f\$ begin insert into public.who values (current_setting('application_name')); return new; end \$f\$; create trigger note before update on ao.harness_versions for each row execute function public.note()" >/dev/null
was=$(rows); rig_deploy bad
ok "text that ends a quote runs nothing and the rows go back as they were: $(said)" '[ $RC = 1 ] && [ "$(q "select to_regclass('\''public.pwned'\'') is null")" = t ] && [ "$(rows)" = "$was" ] && ! grep -q "not put back" <<<"$(status_field text)"'
ok "every write of a harness row is the app account's, so a trigger on the table is never the superuser's" '[ "$(q "select string_agg(distinct a, '\'','\'') from public.who")" = as_ao_app ]'

fresh paths; q "$HV" >/dev/null; mkdir -p $RIG/app/harness $RIG/live/versions
tree $RIG/victim v; tree $RIG/app/harness/open/1 o; chmod 666 $RIG/app/harness/open/1/run; tree $RIG/app/harness/suid/1 s; chmod 4755 $RIG/app/harness/suid/1/run
mkdir -p $RIG/app/harness/link; ln -s $RIG/victim $RIG/app/harness/link/1; tree $RIG/app/harness/good/1 g
row up 1 "$RIG/live/versions/../../victim"; row dots 1 "$RIG/app/harness/../../victim"; row open 1 $RIG/app/harness/open/1; row suid 1 $RIG/app/harness/suid/1
row link 1 $RIG/app/harness/link/1; row far 1 $RIG/victim; row '../../esc' 1 $RIG/app/harness/good/1; row good 1 $RIG/app/harness/good/1
was=$(q "select path from ao.harness_versions where name<>'good' order by id"); rig_deploy good
ok "only the tree that is inside the harness directory and closed to others comes along" '[ $RC = 0 ] && [ "$(ls $(vdir)/app/harness)" = good ] && [ "$(q "select path from ao.harness_versions where name='\''good'\''")" = $(vdir)/app/harness/good/1 ]'
ok "nothing outside is linked, the other rows stay, and it is said" '[ $(stat -c %h $RIG/victim/run) = 1 ] && [ "$(q "select path from ao.harness_versions where name<>'\''good'\'' order by id")" = "$was" ] && grep -q "not carried into the new version: harness open 1" <<<"$OUT"'
ok "nothing in the version is writable by group or other" '[ -z "$(find $(vdir) -perm /022 ! -type l)" ]'
# the app's harness directory itself swapped for a link
rm -rf $RIG/app/harness; mkdir -p $RIG/else/z/1; echo z > $RIG/else/z/1/run; ln -s $RIG/else $RIG/app/harness; row z 1 $RIG/app/harness/z/1; rig_deploy next
ok "a harness directory that is a link carries nothing from where it leads" '[ $RC = 0 ] && [ ! -e $(vdir)/app/harness/z ]'

echo "== after kill -9 and a start the other parts go back too, or are named"
fresh rsquid; RIG_KILL_AT=restart rig_deploy brk; RIG_SQUID_SAYS=down start; text=$(status_field text)
ok "the old proxy step ran and its failure is named: $text" '[ $SRC = 0 ] && runs old && grep -q "not put back: the egress proxy\." <<<"$text"'
rig_new rhms; RIG_MEMORY=yes rig_deploy hms1; [ $RC = 0 ] || { fail "rhms: first deploy"; show; finish; }
RIG_MEMORY=yes RIG_KILL_AT=restart rig_deploy hms2; echo AO_MEMORY=yes > $RIG/etc/instance.env; : > $RIG/systemctl.log; start
ok "the memory service is restarted on the program that went back" '[ $SRC = 0 ] && runs hms1 && grep -q "rev_of hms1\|hms $(rev_of hms1)" $RIG/rootbin/hms && grep -q "^restart ao-hms.service" $RIG/systemctl.log'

echo "== the way back dies, or a service is started while it works"
fresh after; data=$(rig_data); RIG_AT_RESTORE=die-after rig_deploy breaking; [ -f $RIG/live/mark ] || fail "after: no mark"; start
ok "died right after the restore: the status still says the data is the backup's: $(status_field text)" '[ $SRC = 0 ] && runs old && [ "$(rig_data)" = "$data" ] && grep -qE "restored from this update.s backup of [0-9-]{10}" <<<"$(status_field text)"'
fresh before; data=$(rig_data); RIG_AT_RESTORE=die-before rig_deploy breaking; [ -f $RIG/live/mark ] || fail "before: no mark"; start
ok "died before the restore: the next start restores" '[ $SRC = 0 ] && runs old && [ "$(rig_data)" = "$data" ] && grep -q "restored from this update" <<<"$(status_field text)"'
fresh during; RIG_AT_RESTORE=start rig_deploy breaking
ok "a start during the restore fails and starts nothing: $(cat $RIG/during 2>/dev/null)" '[ "$(cat $RIG/during)" = "1 " ] && runs old && [ ! -e $RIG/live/mark ]'

echo "== the record of what runs does not name what answers"
fresh record; printf '%040d\n' 0 > $RIG/state/deployed.ao_app; printf '%040d\n' 0 > $RIG/live/current/REVISION; snap=$(rig_snapshot); rig_deploy good
ok "refused with nothing changed, and the command is named: $(said)" '[ $RC = 3 ] && [ "$(rig_snapshot)" = "$snap" ] && grep -q "revision $(rev_of old) answers" <<<"$OUT" && grep -qF "echo $(rev_of old) | sudo tee $RIG/state/deployed.ao_app" <<<"$OUT"'
fresh unrecorded; rig_deploy good; printf '%s\n' $(rev_of old) > $RIG/state/deployed.ao_app; rig_deploy next
ok "killed between healthy and the record: the current version says what runs, and the next update goes on: exit $RC" '[ $RC = 0 ] && runs next && [ "$(cat $RIG/state/deployed.ao_app)" = "$(rev_of next)" ]'

echo "== clean-up, disk"
fresh clean; q "insert into ao.runs values (2,'running')" >/dev/null; rig_deploy good; rig_deploy next
ok "while a run is live no version is removed" '[ $(ls $RIG/live/versions | wc -l) = 3 ]'
q "delete from ao.runs where id=2" >/dev/null; prev=$(cur); rig_deploy good
ok "else the current and the previous version stay" '[ $(ls $RIG/live/versions | wc -l) = 2 ] && [ -d $RIG/live/$prev ] && [ -d $(vdir) ]'
snap=$(rig_snapshot); printf '#!/bin/sh\necho h; echo "d 100 99 1 99%% /"\n' > $RIG/path/df; chmod +x $RIG/path/df; rig_deploy next
ok "too little disk space: exit 3, nothing changed: $(said)" '[ $RC = 3 ] && [ "$(rig_snapshot)" = "$snap" ] && [ $(ls $RIG/live/versions | wc -l) = 2 ] && grep -q "disk space" <<<"$OUT"'

echo "== a part that cannot be put back is named"
fresh part; printf 'echo "squid: down"; exit 1\n' > $T/rel-old/ops/squid/refresh.sh; rig_deploy bad; text=$(status_field text)
ok "named: $text" '[ $RC = 1 ] && grep -q "not put back: the egress proxy\." <<<"$text" && runs old'
mkrel old 1

echo "== attaching the memory service"
mkrel hms 8 healthy hms
for how in step kill good; do
  rig_new mem-$how; rig_deploy hms; [ $RC = 0 ] || { fail "mem: first deploy"; show; finish; }
  echo AO_PROFILE=product > $RIG/etc/instance.env; before=$(cur); rig_receive hms; /bin/sleep 1.1
  attach() { RC=0; OUT=$(AO_DEPLOY_TEST_LOCKDIR=$RIG/lock bash -c 'echo $$ > "$RIG/pid"; exec bash "$0"' $T/rel-hms/ops/memory/attach.sh 2>&1) || RC=$?; }
  # attach.sh runs deploy.sh as a child: the killed stand-in is found through the mark
  case $how in
    step) RIG_STOP_AT=layout attach;;
    kill) RIG_STOP_AT=killed attach; start;;
    good) attach;;
  esac
  if [ $how = good ]; then ok "a good attach records it: AO_MEMORY=yes, hms in place" '[ $RC = 0 ] && grep -qx AO_MEMORY=yes $RIG/etc/instance.env && [ -e $RIG/rootbin/hms ]'
  else ok "attach, $how: the choice is as before, no memory program, the previous version current" '[ $RC != 0 ] && ! grep -q "^AO_MEMORY=yes" $RIG/etc/instance.env && [ ! -e $RIG/rootbin/hms ] && [ "$(cur)" = "$before" ] && runs hms'; fi
done

echo "== a release from before whole versions"
OLD=b6b1aba7
if git cat-file -e $OLD^{commit} 2>/dev/null; then
  mkdir -p $T/oldops; git archive $OLD ops | tar -x -C $T/oldops
  OPS_FROM=$T/oldops mkrel pre 9
  # the first update, from an install the old release made, failing and good
  rig_new first; rig_deploy pre; [ $RC = 0 ] || { fail "pre-card deploy: exit $RC"; show; finish; }
  RIG_KILL_AT=restart rig_deploy brk; start
  ok "first update, breaking and killed after the switch: the old release's version runs" '[ $SRC = 0 ] && runs pre && [ ! -e $RIG/live/mark ] && [ "$(q "select title from ao.cards where id=2")" = two ]'
  rig_deploy good
  ok "first update, good" '[ $RC = 0 ] && runs good && one'
  v=$(vdir); sum=$(sums $v); rig_deploy pre
  ok "the old release deployed over it leaves the version's files as they were" '[ $RC = 0 ] && runs pre && [ "$(sums $v)" = "$sum" ]'
  rig_deploy next
  ok "and the next update is healthy" '[ $RC = 0 ] && runs next && one'
else echo "NOT RUN  a release from before whole versions: commit $OLD is not in this clone"; fi
echo "== the older releases are removed, never one that a kept version or the settle step uses"
C=$T/recv; mkdir -p $C/path $C/tar/bin $C/lib/paranoia-live/x/versions/v1
sed -e "s#/usr/local/lib#$C/lib#g" -e "s#/srv/ao_app#$C/none#g" -e "s#/etc/ao_\*#$C/none*#g" -e "s#/var/lib/paranoia#$C/none#g" -e 's/! -user root -o//' ops/release-recv.sh > $C/recv.sh
printf '#!/bin/sh\nfor a; do d=$a; done; mkdir -p "$d"\n' > $C/path/install; chmod +x $C/path/install
rel() { printf "$1%.0s" {1..40}; }
for i in 1 2 3 4; do mkdir -p $C/lib/paranoia/$(rel $i); touch -d "2026-01-0$i" $C/lib/paranoia/$(rel $i)/RELEASE; done
rel 1 > $C/lib/paranoia-live/x/versions/v1/REVISION; echo "exec $C/lib/paranoia/$(rel 2)/ops/settle.sh" > $C/lib/paranoia-live/x/settle.sh
echo hi > $C/tar/bin/ao; (cd $C/tar/bin && sha256sum ao > SHA256SUMS); rel 5 > $C/tar/REVISION; tar -C $C/tar -cf $C/r.tar .
RC=0; OUT=$(PATH=$C/path:$PATH KEEP=1 REV=$(rel 5) SHA=$(sha256sum $C/r.tar | cut -d' ' -f1) KIND=main VER=1.0.0 bash $C/recv.sh < $C/r.tar 2>&1) || RC=$?
left=$(ls $C/lib/paranoia | cut -c1 | tr -d '\n')
ok "kept: the new one, the version's, the settle step's and the KEEP newest of the rest: $left" '[ $RC = 0 ] && [ "$left" = 1245 ]'

echo "== the backup of an update that is not over survives the clean-up"
C=$T/bk; mkdir -p $C/path; printf '#!/bin/sh\necho dump\n' > $C/path/sudo; chmod +x $C/path/sudo
read -r ah bh bd lv < <(bash -c '. ops/pins.txt; . ops/instance.sh; echo "$APP_HOME $BRK_HOME $BACKUP_DIR $LIVE"')
printf '#!/bin/sh\nshift 3; exec "$@"\n' > $C/path/runuser; chmod +x $C/path/runuser
mkdir -p $C$ah/bin $C$bh/bin $C$bd $C$lv $C/var/lib/paranoia; echo r > $C/var/lib/paranoia/deployed.ao_app; echo a > $C$ah/bin/ao; echo b > $C$bh/bin/ao-broker
for t in 20260101T000000Z 20260102T000000Z 20260103T000000Z; do for f in ao-$t.dump ao-app-bin-$t ao-broker-bin-$t REVISION-$t; do echo x > $C$bd/$f; done; done
echo "{\"dump\":\"$C$bd/ao-20260101T000000Z.dump\"}" > $C$lv/mark
RC=0; OUT=$(PATH=$C/path:$PATH AO_BACKUP_KEEP=1 AO_BACKUP_TEST_ROOT=$C AO_BACKUP_TEST_TS=20260104T000000Z bash ops/backup.sh 2>&1) || RC=$?
left=$(cd $C$bd && ls ao-*.dump | cut -c4-11 | tr '\n' ' ')
ok "the marked set and the newest stay: $left" '[ $RC = 0 ] && [ "$left" = "20260101 20260104 " ]'
rm $C$lv/mark; RC=0; OUT=$(PATH=$C/path:$PATH AO_BACKUP_KEEP=1 AO_BACKUP_TEST_ROOT=$C AO_BACKUP_TEST_TS=20260105T000000Z bash ops/backup.sh 2>&1) || RC=$?
ok "without the mark only the newest stays" '[ $RC = 0 ] && [ "$(cd $C$bd && ls ao-*.dump)" = ao-20260105T000000Z.dump ]'

echo "== removing an instance takes its versions and its settle unit"
C=$T/un; mkdir -p $C/ops $C/etc $C/lib/paranoia-live/x/versions/v1 $C/lib/paranoia-live/y
echo AO_INSTANCE_OF=x > $C/etc/instance.env
printf 'N=$AO_INST MARKER=%s ETC=%s LIVE=%s CRED=%s STATE=%s\n' $C/etc/instance.env $C/etc $C/lib/paranoia-live/x $C/cred-ao_x $C/state > $C/ops/instance.sh
sed -n '/^if \[ -n "\$UNINSTALL" \]; then/,/^fi$/p' ops/install.sh > $C/block.sh
# every command that could touch this machine is a function that only writes what it was asked
OUT=$(cd $C && T=$C bash -c 'set -euo pipefail; R=$T UNINSTALL=x U_APP=ao-x U_BRK=b-x U_HMS=h-x U_NTFY=n-x U_BAO=v-x APP_U=a BRK_U=b HMS_U=h NTFY_U=n EXP_U=e PG_CLUSTER=c POSTGRES_MAJOR=1
  systemctl() { echo "systemctl $*" >> $T/said; }; id() { return 1; }; pg_lsclusters() { :; }
  rm() { echo "rm $*" >> $T/said; case ${!#} in $T/*) command rm "$@";; esac; }
  . $T/block.sh' 2>&1) && RC=0 || RC=$?
ok "its versions are gone, another install's stay, its settle unit is off and removed" '[ $RC = 0 ] && [ ! -e $C/lib/paranoia-live/x ] && [ -d $C/lib/paranoia-live/y ] && grep -qx "systemctl disable --now paranoia-settle-x.service" $C/said && grep -qx "rm -f /etc/systemd/system/paranoia-settle-x.service" $C/said'

echo "== root asks the app's tables as the app account"
ok "no query on an app-owned table runs as the database superuser" '! grep -niE "(pgsu|sudo -u postgres psql|pg \"\$DB\").*(from|join) ao\." ops/*.sh'

echo "== PAR-235: a stop signal between the update's mark and the migration leaves nothing behind"
# wrap <command> <body>: a stand-in that sends RIG_SIGNAL to the whole group, once, when the body reaches the point RIG_POINT names
wrap() { mkstub $RIG/path/$1 "real=\$(PATH=$RIG_PATH0 command -v $1)
hit() { [ \"\${RIG_POINT:-}\" = \$1 ] && [ ! -f \$RIG/signalled ] || return 0; : > \$RIG/signalled; kill -\$RIG_SIGNAL 0; }
$2"; }
points() {
  wrap sync 'if [ $# = 0 ]; then [ ! -e $RIG/live/mark ] || hit flush
elif [ ! -e $RIG/live/mark ]; then [[ $1 != */live/mark.new ]] || hit draft
else ! grep -qs "refreshing the egress" "$1" || hit step-proxy; ! grep -qs "migrating the database" "$1" || hit step-migrate; fi
exec $real "$@"'
  wrap ln '$real "$@"; rc=$?; [[ "$*" != */live/mark ]] || hit linked; exit $rc'
  wrap rm '$real "$@"; rc=$?; [[ "$*" != */live/mark.new || ! -e $RIG/live/mark ]] || hit removed; exit $rc'
}
printf '%s\n' 'if [ "${RIG_POINT:-}" = proxy ] && [ ! -f $RIG/signalled ]; then : > $RIG/signalled; kill -$RIG_SIGNAL 0; fi; echo "squid: ok"' > $T/rel-good/ops/squid/refresh.sh
for c in draft:INT linked:INT removed:INT flush:HUP flush:INT flush:TERM step-proxy:INT proxy:INT step-migrate:INT; do
  IFS=: read -r point sig <<<"$c"; fresh s-$point-$sig; tree $RIG/app/harness/x/1 1; tree $RIG/app/harness/x/2 2; q "$HV" >/dev/null
  q "insert into ao.harness_versions(name,version,path,tree_sha256,is_current,proof) values ('x','1','$RIG/app/harness/x/1','h1',true,'{\"p\":1}'),('x','2','$RIG/app/harness/x/2','h2',false,null)" >/dev/null
  rig_receive good; points; before=$(ls $RIG/live/versions)
  RIG_POINT=$point RIG_SIGNAL=$sig rig_signalled "exec bash $T/rel-good/ops/deploy.sh"
  ok "$sig at $point: exit $RC, no mark, no draft, no new version" '[ -f $RIG/signalled ] && [ $RC = 3 ] && [ -z "$(ls $RIG/live | grep "^mark")" ] && [ "$(ls $RIG/live/versions)" = "$before" ] && grep -q "nothing was deployed" <<<"$(status_field text)"'
  [ $point = flush ] || continue
  q "update ao.harness_versions set is_current = (version='2'), proof = case version when '2' then '{\"p\":2}'::jsonb else proof end" >/dev/null
  was=$(rows); cp $RIG/state/deploy/status.json $RIG/status.was; start
  ok "$sig at $point, then a start: the owner's harness choice and the status stay" '[ $SRC = 0 ] && [ "$(rows)" = "$was" ] && cmp -s $RIG/status.was $RIG/state/deploy/status.json'
done

# another update's mark, with this process's number but another start time, appears before this one links its own
fresh s-other; rig_receive good
wrap ln 'if [[ "$*" == */live/mark ]]; then
  printf "{\"pid\":%s,\"pstart\":\"0\",\"boot\":\"%s\",\"old\":\"o\",\"new\":\"n\"}\n" $PPID "$(cat /proc/sys/kernel/random/boot_id)" > $RIG/live/mark
  cp $RIG/live/mark $RIG/mark.was; $real "$@"; rc=$?; : > $RIG/signalled; kill -INT 0; exit $rc; fi
exec $real "$@"'
rig_signalled "exec bash $T/rel-good/ops/deploy.sh"
ok "another update's mark keeps its bytes: exit $RC" '[ -f $RIG/signalled ] && [ $RC = 3 ] && cmp -s $RIG/mark.was $RIG/live/mark && grep -q "nothing was deployed" <<<"$(status_field text)"'

fresh s-hand; echo AO_PROFILE=product > $RIG/etc/instance.env; mkdir -p $RIG/etc/bootstrap; rig_receive good; points; : > $RIG/systemctl.log
RIG_POINT=flush RIG_SIGNAL=INT rig_signalled "exec bash $T/rel-good/ops/install.sh"
ok "upgrade by hand stopped in the flush: no app restart, no mark: $(status_field text)" '[ -f $RIG/signalled ] && [ $RC = 130 ] && [ ! -e $RIG/live/mark ] && ! grep -q "^restart ao.service" $RIG/systemctl.log && ! grep -q "were put back" <<<"$(status_field text)"'

finish
