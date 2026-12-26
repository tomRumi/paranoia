#!/usr/bin/env bash
# ops-backend, PAR-26: how a failed update ended is told as it is, on the terminal and in the status file the Update Paranoia page reads: which version really answers, whether the
# database was restored and to the backup of what time, what is not healthy. The four endings (the old version healthy; the database restored; the restore failed; the old version not
# healthy either), a step that just stops half way, nothing answering at all, a healthy update, and the upgrade by hand (ops/install.sh). The real ops/deploy.sh and ops/install.sh on
# the stand-in box of lib/update-rig.sh. Run: testdb bash ci/features/ops/update-outcome.sh   (AO_KEEP_STATUS=<dir> keeps each ending's status.json)
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/features/ops/lib/update-rig.sh
AT='[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2} UTC'
fresh() { rig_new "$1"; rig_deploy old; [ $RC = 0 ] || { fail "$1: the first deploy: exit $RC"; show; finish; }; }
mkrel old 1; mkrel good 2; mkrel bad 3 unhealthy nohms additive; mkrel breaking 4 unhealthy nohms breaking
declare -A END
# ending <name> <exit> <regex of the whole text>: the status file holds the text, the terminal ends on the same words, and it matches
ending() {
  local name=$1 want=$2 re=$3 text; text=$(status_field text); END[$name]=$text
  [ -z "${AO_KEEP_STATUS:-}" ] || cp $RIG/state/deploy/status.json "$AO_KEEP_STATUS/$name.json"
  [ $RC = "$want" ] || fail "$name: exit $RC, want $want"
  [ "$(said)" = "$text" ] || { fail "$name: the terminal and the status file differ: $(said) | $text"; return; }
  grep -qE "^$re\$" <<<"$text" && pass "$name: $text" || fail "$name: $text"
}
runs() { [ "$(curl -s x | jq -r .revision)" = "$(rev_of $1)" ] || fail "but revision $(rev_of $1) does not answer"; }

echo "== healthy"
fresh good; rig_deploy good
[ "$(status_field state)" = deployed ] || fail "healthy: state $(status_field state)"
ending healthy 0 'main 2222222 \(9\.2\.0\) runs on production, healthy\.'; runs good

echo "== the old version healthy"
fresh back; rig_deploy bad
[ "$(status_field state)" = failed ] || fail "back: state $(status_field state)"
ending back 1 'main 3333333 \(9\.3\.0\) failed its deploy while checking the health of the new release\. The previous programs were put back\. .* The data stays: no migration that the previous program cannot read was applied\. Revision 1111111 answers, healthy\.'; runs old

echo "== the database restored"
fresh restored; rig_deploy breaking
ending restored 1 "main 4444444 \(9\.4\.0\) failed its deploy .*The database was restored from this update's backup of $AT: what was written after that time \(cards, runs, settings\) is gone\. Revision 1111111 answers, healthy\."; runs old

echo "== the restore failed"
fresh unrestored; RIG_RESTORE_FAILS=1 rig_deploy breaking
ending unrestored 1 "main 4444444 \(9\.4\.0\) failed its deploy .*The database restore from the backup of $AT FAILED: the database is as the new release left it\. Revision 1111111 answers but is not healthy \(journalctl -u ao\.service\)\."
[ "$(psql -d $RIG_DB -tAc 'select max(version) from ao.schema_version')" = 2 ] && ! grep -q 'was restored' <<<"${END[unrestored]}" && pass "... and the database is indeed still the new one, and no restore is claimed" || fail "restore failed: the claim is wrong"

echo "== the old version not healthy either"
fresh both; sed -i --follow-symlinks 's/^# healthy=1/# healthy=0/' $RIG/app/bin/ao; rig_deploy bad
ending both 1 'main 3333333 \(9\.3\.0\) failed its deploy .*Revision 1111111 answers but is not healthy \(journalctl -u ao\.service\)\.'; runs old

echo "== nothing answers"
fresh silent; RIG_NO_START=1 rig_deploy bad
ending silent 1 'main 3333333 \(9\.3\.0\) failed its deploy .*Nothing answers on 127\.0\.0\.1:8310 \(journalctl -u ao\.service\)\.'

echo "== a step stops half way (the vault layout, before the switch)"
fresh stopped; RIG_STOP_AT=layout rig_deploy good
ending stopped 1 'main 2222222 \(9\.2\.0\) failed its deploy while applying the vault layout\. The previous programs were put back\. .* The data stays: no migration that the previous program cannot read was applied\. Revision 1111111 answers, healthy\.'; runs old

echo "== the four endings differ"
[ "$(printf '%s\n' "${END[back]}" "${END[restored]}" "${END[unrestored]}" "${END[both]}" | sort -u | wc -l)" = 4 ] && pass "four endings, four texts" || fail "two endings read the same"

echo "== the upgrade by hand (ops/install.sh)"
for c in "bad:Revision 1111111 answers, healthy\.:The data stays" "breaking:Revision 1111111 answers, healthy\.:The database was restored from this update's backup of $AT"; do
  rel=${c%%:*}; db=${c#*healthy\\.:}
  fresh hand-$rel; echo AO_PROFILE=product > $RIG/etc/instance.env; mkdir -p $RIG/etc/bootstrap; rm -f $RIG/state/deploy/status.json
  rig_install $rel
  text=$(status_field text)
  [ $RC = 1 ] && [ "$(said)" = "$text" ] && grep -qE "$db" <<<"$text" && grep -qE 'Revision 1111111 answers, healthy\.$' <<<"$text" && pass "install.sh, $rel: $text" || { fail "install.sh, $rel: exit $RC: $text"; show 30; }
  runs old
done

echo "== the upgrade by hand stops: install.sh has left the version's parts to the deploy, and they are the previous ones"
mkrel mem 5 healthy hms; mkrel mem2 6 healthy hms
hand() {   # a product install with the memory service, on release mem
  rig_new "$1"; RIG_MEMORY=yes rig_deploy mem; [ $RC = 0 ] || { fail "$1: the first deploy: exit $RC"; show; finish; }
  echo AO_PROFILE=product > $RIG/etc/instance.env; mkdir -p $RIG/etc/bootstrap; rm -f $RIG/state/deploy/status.json
}
KEPT='The programs and files on disk are still the previous ones\.|The previous programs were put back\. .*'
PARTS='ops/install\.sh had already started putting these parts of this release in place, and they stay: box setup\.'
told() {   # <name> <exit> <regex>: as ending(); only the box step is install.sh's own, and what ran before runs on, the memory service included
  ending "$1" "$2" "$3"
  cmp -s $RIG/rootbin/hms $T/rel-mem/bin/hms && runs mem || fail "$1: the memory service or the app is not the previous one"
}
# the backup is refused: BACKUP_DIR cannot be made
hand hand-backup; rm -rf $RIG/backup; : > $RIG/backup; RIG_MEMORY=yes rig_install mem2
told hand-backup 1 "main 6666666 \(9\.6\.0\) failed its deploy while checking the release and this install: the backup refused or failed: [^ .].*The app's programs are still the previous ones\. $PARTS.*Revision 5555555 answers, healthy\."
hand hand-proxy; RIG_MEMORY=yes RIG_SQUID_SAYS="the proxy did not start" rig_install mem2
told hand-proxy 1 "main 6666666 \(9\.6\.0\) failed its deploy while refreshing the egress proxy: the proxy step failed: the proxy did not start\. The app's programs are still the previous ones\. $PARTS.*Revision 5555555 answers, healthy\."

hand hand-after; RIG_MEMORY=yes RIG_STOP_AT=export rig_install mem2
[ "$(status_field state)" = deployed ] || fail "hand-after: state $(status_field state)"
ending hand-after 1 'main 6666666 \(9\.6\.0\) runs on production, but: ops/install\.sh stopped while setting up what follows the deploy .*\(exit 1\): run it again once the cause is fixed\.'; runs mem2
hand hand-locked; mkdir -p $RIG/lock; exec 7>>$RIG/lock/deploy.lock; flock 7
printf '#!/bin/sh\n[ "$1" != -w ] || exit 1\nexec /usr/bin/flock "$@"\n' > $RIG/path/flock; chmod +x $RIG/path/flock; RIG_MEMORY=yes rig_install mem2; exec 7>&-
told hand-locked 1 "main 6666666 \(9\.6\.0\) failed its deploy while starting the deploy\. The app's programs are still the previous ones\. $PARTS.*Revision 5555555 answers, healthy\."

# ops/deploy.sh alone is killed: install.sh finds its mark and puts the previous version back
hand hand-killed; RIG_MEMORY=yes RIG_STOP_AT=killed rig_install mem2
told hand-killed 137 "main 6666666 \\(9\\.6\\.0\\) failed its deploy while applying the vault layout\\. ($KEPT).*ops/install\\.sh had already started .*Revision 5555555 answers, healthy\\."
[ ! -f $RIG/live/mark ] || fail "hand-killed: the mark is still there"

echo "== the whole process group is interrupted: Ctrl-C, a closed terminal, a TERM"
BACK="The previous programs were put back\. .* The database was restored from this update's backup of $AT: what was written after that time \(cards, runs, settings\) is gone\."
for c in INT:130 HUP:129 TERM:143; do
  sig=${c%:*}
  fresh sig-$sig; echo AO_PROFILE=product > $RIG/etc/instance.env; mkdir -p $RIG/etc/bootstrap; rm -f $RIG/state/deploy/status.json
  RIG_SIGNAL=$sig rig_signalled "exec bash $T/rel-breaking/ops/install.sh"
  ending sig-$sig ${c#*:} "main 4444444 \(9\.4\.0\) failed its deploy while applying the vault layout\. $BACK ops/install\.sh had already started .*Revision 1111111 answers, healthy\."
  cmp -s $RIG/app/bin/ao $T/rel-old/bin/ao || fail "sig-$sig: the previous program is not on disk"
done
fresh sig-twice; rm -f $RIG/state/deploy/status.json
RIG_SIGNAL=INT RIG_SIGNAL_AGAIN=1 rig_signalled "exec bash $T/rel-breaking/ops/deploy.sh"
ending sig-twice 130 "main 4444444 \(9\.4\.0\) failed its deploy while applying the vault layout\. $BACK Revision 1111111 answers, healthy\."
# before the deploy, and with a reader of the output that the signal takes along (a terminal that is gone)
hand sig-early; RIG_MEMORY=yes RIG_SIGNAL=INT RIG_SIGNAL_EARLY=1 rig_signalled "exec bash $T/rel-mem2/ops/install.sh"
ending sig-early 130 "main 6666666 \(9\.6\.0\) failed its deploy while checking the vault\. The app's programs are still the previous ones\. ops/install\.sh had already started .*Revision 5555555 answers, healthy\."
for s in install deploy; do
  fresh gone-$s; echo AO_PROFILE=product > $RIG/etc/instance.env; mkdir -p $RIG/etc/bootstrap; rm -f $RIG/state/deploy/status.json
  RIG_SIGNAL=HUP rig_signalled "trap : HUP; bash $T/rel-breaking/ops/$s.sh 2>&1 | cat"   # the outer shell outlives the signal: it waits for the script
  text=$(status_field text)
  [ "$(status_field state)" = failed ] && grep -qE "$BACK" <<<"$text" && pass "ops/$s.sh, its reader gone: $text" || fail "ops/$s.sh, its reader gone: $(status_field state): $text"
done

echo "== ops/autodeploy.sh puts deploy.sh's words on the page"
ST=$T/st; mkdir -p $ST; eval "$(grep '^said() ' ops/autodeploy.sh)"
echo 'the words deploy left' > $ST/outcome; [ "$(said fallback)" = 'the words deploy left' ] && rm $ST/outcome && [ "$(said fallback)" = fallback ] && pass "said: deploy's words, else the fallback" || fail "said"
grep -q 'PARANOIA_DEPLOY_OUTCOME=$ST/outcome bash $B/$tip/ops/deploy.sh' ops/autodeploy.sh && grep -q 'x=$(said "$(deploy_text $rc)")' ops/autodeploy.sh && pass "autodeploy.sh asks deploy for them and writes them" || fail "autodeploy.sh does not pass the outcome on"
finish
