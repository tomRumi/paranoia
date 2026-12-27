#!/usr/bin/env bash
# M0.6 proof 0h: ops/backup.sh never overwrites a backup. The rollback point of the pre-ff52d16 deploy was lost when a copy of the step with a fixed suffix wrote over it.
# With the clock forced (AO_BACKUP_TEST_TS) to a suffix whose backup exists: for each of the four target files in turn, the script refuses with that path named, exits nonzero, leaves that file's
# content as it was and writes nothing else; and with nothing in the way it writes the four files, mode 600, root dir mode 700. Stand-ins: a sudo that prints a dump; under the test root root's record of what runs, and a current whole version with its programs and the unit that runs it.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT; export AO_BACKUP_TEST_ROOT=$T/r AO_BACKUP_TEST_TS=20261113T063901Z
V=$T/r/usr/local/lib/paranoia-live/app/current REC=$T/r/var/lib/paranoia/deployed.ao_app
mkdir -p $T/bin $V/app/bin $V/broker/bin $T/r/etc/systemd/system ${REC%/*}; printf '#!/bin/sh\necho DUMP\n' > $T/bin/sudo; chmod +x $T/bin/sudo; export PATH=$T/bin:$PATH
echo BIN > $V/app/bin/ao; echo BIN > $V/broker/bin/ao-broker; : > $V/.complete; echo abc123 > $REC
echo 'ExecStart=/usr/local/lib/paranoia-live/app/current/app/bin/ao serve' > $T/r/etc/systemd/system/ao.service
D=$T/r/root/fn-backup; S=$AO_BACKUP_TEST_TS
modes() { stat -c %a "$@" 2>/dev/null || stat -f %Lp "$@"; }
echo "== 1. nothing in the way: four files, root-only"
out=$(ops/backup.sh 2>&1) && pass "backup ran" || fail "backup failed: $out"
[ "$(ls $D | wc -l | tr -d ' ')" = 4 ] && pass "four files written" || fail "not four files: $(ls $D)"
[ "$(modes $D/* | sort -u)" = 600 ] && [ "$(modes $D)" = 700 ] && pass "files mode 600, directory 700" || fail "modes: $(modes $D $D/*)"
echo "== 2. any one of them in the way: refused, named, unchanged, nothing else written"
for n in ao-$S.dump ao-app-bin-$S ao-broker-bin-$S REVISION-$S; do
  rm -rf $D; mkdir -p $D; echo ORIGINAL > $D/$n
  out=$(ops/backup.sh 2>&1); rc=$?
  [ $rc != 0 ] && echo "$out" | grep -q "$D/$n" && pass "$n in the way: refused, path named ($out)" || fail "$n in the way: exit $rc, output: $out"
  [ "$(cat $D/$n)" = ORIGINAL ] && [ "$(ls $D | wc -l | tr -d ' ')" = 1 ] && pass "$n unchanged, nothing else written" || fail "$n was changed or other files were written: $(ls $D)"
done
echo "== 3. ops/deploy.sh runs the backup first and stops where it refuses (a copy of it in a tree with no build and a stand-in release check that says main, so a deploy that went on could not change anything)"
mkdir -p $T/rel/ops; cp ops/deploy.sh ops/outcome.sh ops/backup.sh ops/pins.txt ops/instance.sh ops/versions.sh ops/settle.sh $T/rel/ops/; printf 'main_release_or_refuse() { return 0; }\n' > $T/rel/ops/main-only.sh
out=$(AO_DEPLOY_TEST_LOCKDIR=$T/lock bash $T/rel/ops/deploy.sh 2>&1); rc=$?
# the one deploy: line is how it ended (ops/outcome.sh): no step of the deploy said anything
[ $rc = 3 ] && echo "$out" | grep -q "$D/REVISION-$S exists, refusing" && [ "$(grep -c '^deploy:' <<<"$out")" = 1 ] && grep -q '^deploy: .*: nothing was deployed; the backup refused or failed:' <<<"$out" && pass "deploy.sh stopped at the refusal: exit $rc, its one deploy: line says nothing was deployed" || fail "deploy.sh went past the refused backup: exit $rc, output: $out"
[ "$(cat $D/REVISION-$S)" = ORIGINAL ] && [ "$(ls $D | wc -l | tr -d ' ')" = 1 ] && pass "and the backup is unchanged" || fail "the backup changed: $(ls $D)"
echo "== 3b. ops/deploy.sh from a tree that is not a release of main (this one) refuses before the backup: nothing is written"
out=$(bash ops/deploy.sh 2>&1); rc=$?
[ $rc != 0 ] && echo "$out" | grep -q '^deploy: REFUSED: .* is not a release of main' && ! grep -q 'backup' < <(echo "$out") && pass "deploy.sh refused first: exit $rc, $(echo "$out" | head -n 1 | cut -c1-120)" || fail "deploy.sh did not refuse a tree that is not a release of main: exit $rc, output: $out"
[ "$(cat $D/REVISION-$S)" = ORIGINAL ] && [ "$(ls $D | wc -l | tr -d ' ')" = 1 ] && pass "and nothing was written to the backup directory" || fail "the backup directory changed: $(ls $D)"
echo "== 4. a first deploy (no deploy passed its health check yet, so no record): nothing to back up, not an error"
rm -rf $D $V/app/bin/ao $REC; out=$(ops/backup.sh 2>&1) && [ ! -e $D ] && pass "exit 0, nothing written ($out)" || fail "first deploy: $out"
echo "== 4b. the retry of a first deploy that failed part way (its binary is there, no record, and no schema to dump): nothing to back up, so the retry is not blocked"
echo BIN > $V/app/bin/ao; out=$(ops/backup.sh 2>&1) && [ ! -e $D ] && pass "exit 0, nothing written ($out)" || fail "retry of a first deploy: $out"
echo "== 5. retention: 11 complete sets + 1 incomplete; the run makes the 12th set; the 10 newest stay, the 2 oldest go, the incomplete files stay"
echo abc123 > $REC; rm -rf $D; mkdir -p $D
mk() { for n in ao-$1.dump ao-app-bin-$1 ao-broker-bin-$1 REVISION-$1; do echo "$1" > $D/$n; done; }
for d in 01 02 03 04 05 06 07 08 09 10 11; do mk 202610${d}T010101Z; done; echo half > $D/ao-20261020T010101Z.dump; echo x > $D/ao-app-bin-20261006T010101Z.old; echo y > $D/ao-broker-bin-20261021T010101Z
out=$(ops/backup.sh 2>&1); rc=$?; echo "$out" | sed 's/^/   /'
[ $rc = 0 ] && echo "$out" | grep -q 'removed set 20261001T010101Z' && echo "$out" | grep -q 'removed set 20261002T010101Z' && ! grep -q 'removed set 202610\(0[3-9]\|1\)' < <(echo "$out") && pass "the 2 oldest complete sets were removed and printed" || fail "retention output wrong (exit $rc)"
[ ! -e $D/ao-20261002T010101Z.dump ] && [ -e $D/ao-20261003T010101Z.dump ] && [ -e $D/REVISION-$S ] && pass "oldest gone, third oldest and the new set stay" || fail "wrong sets removed: $(ls $D)"
[ -e $D/ao-20261020T010101Z.dump ] && [ -e $D/ao-app-bin-20261006T010101Z.old ] && [ -e $D/ao-broker-bin-20261021T010101Z ] && echo "$out" | grep -q 'left alone: .*ao-20261020T010101Z.dump' && pass "incomplete and foreign files stay, printed as left alone" || fail "an incomplete file was removed or not printed"
n=$(ls $D | grep -c '^REVISION-.*Z$'); [ "$n" = 10 ] && pass "10 complete sets kept" || fail "$n REVISION files after the run (want 10 complete sets)"
echo "== 5b. a refused run deletes nothing"
before=$(ls $D | sort | md5sum 2>/dev/null || ls $D | sort | md5); out=$(ops/backup.sh 2>&1); rc=$?
[ $rc != 0 ] && [ "$before" = "$(ls $D | sort | md5sum 2>/dev/null || ls $D | sort | md5)" ] && ! grep -q removed < <(echo "$out") && pass "refused (the new set exists): nothing removed" || fail "a refused run changed $D"
echo "== 5c. AO_BACKUP_KEEP of 0 or text is refused before anything is written"
out=$(AO_BACKUP_KEEP=0 AO_BACKUP_TEST_TS=20261114T000000Z ops/backup.sh 2>&1); [ $? != 0 ] && [ ! -e $D/REVISION-20261114T000000Z ] && pass "keep=0 refused: $out" || fail "keep=0 accepted"
finish
