#!/usr/bin/env bash
# Proof 0j: ops/nightly-backup.sh (review 2026-12-12 B1). With stand-ins for sudo (psql, pg_dump, pg_dumpall), bao and restic under a test root:
#   1. a first run stages both databases, the roles and the vault snapshot (root-only, with their sums), makes the repositories' password once (create-only, never printed),
#      stores the stage and the trees in the local repository and forgets by 14 daily and 8 weekly; the status says ok, with the snapshot, and "none" off the box
#   2. a second run makes no new password and no new repository
#   3. the retention comes from the instance settings; a setting that is not a whole number of at least 1 is refused before anything is stored or forgotten, the status names it
#   4. an off-box target declared as the credential backup-offsite gets the same backup and retention; its keys and the password travel in the environment, never on an argv
#   5. a step that fails (a dump, the local store) stops the run before any forget, nonzero, and the status names the step
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT; export AO_NIGHTLY_TEST_ROOT=$T/r P=$T; mkdir -p $T/bin $T/vault $T/r/srv/forgejo/repos $T/r/etc/forgejo $T/r/etc/ao_app $T/r/srv/ao_hms/memory
echo REPO > $T/r/srv/forgejo/repos/x; echo INI > $T/r/etc/forgejo/app.ini; echo ENV > $T/r/etc/ao_app/app.env ; echo NOTE > $T/r/srv/ao_hms/memory/n.md
cat > $T/bin/sudo <<'S'
#!/bin/bash
shift 2; c=$1; shift; echo "$c $*" >> $P/sudo.log
case $c in
  psql) case "$*" in *backup_keep_daily*) cat $P/daily 2>/dev/null || true;; *backup_keep_weekly*) cat $P/weekly 2>/dev/null || true;; *pg_database*) echo 1;; esac;;
  pg_dump) [ ! -e $P/fail_dump ] || exit 3; echo "DUMP ${*: -1}";;
  pg_dumpall) echo GLOBALS;;
esac
S
cat > $T/bin/bao <<'S'
#!/bin/bash
echo "$*" >> $P/bao.log
case "$1 $2" in
  "write -field=token"*) echo TOKEN;;
  "operator raft") echo SNAP > "$5";;
  "kv get") case "$*" in *backup-offsite*) [ -s $P/vault/off ] && cat $P/vault/off || exit 2;; *) [ -s $P/vault/pw ] && cat $P/vault/pw || exit 2;; esac;;
  "kv put") case "$*" in *-cas=0*restic_password=-*) [ ! -s $P/vault/pw ] || exit 2; cat > $P/vault/pw;; *) exit 9;; esac;;
esac
S
cat > $T/bin/restic <<'S'
#!/bin/bash
echo "argv: $*" >> $P/restic.log; echo "env: pw=${RESTIC_PASSWORD:+set} key=${AWS_ACCESS_KEY_ID:-}" >> $P/restic.log
repo=$2; m=$P/repo-$(echo "$repo" | md5sum | cut -c1-8)
case $3 in
  cat) [ -e $m ];; init) echo init >> $P/restic.log; touch $m;;
  backup) [ ! -e $P/fail_backup ] || exit 1; echo '{"message_type":"summary","snapshot_id":"snap'$RANDOM'"}';;
  forget|check) ;;
esac
S
chmod +x $T/bin/*; export PATH=$T/bin:$PATH
ST=$T/r/var/lib/paranoia/backup/ao.json; SG=$T/r/var/backups/paranoia/ao/stage
run() { : > $T/restic.log; out=$(ops/nightly-backup.sh 2>&1); rc=$?; }

echo "== 1. first run: staged, password made once, stored, forgotten by 14 daily and 8 weekly, status ok"
run; echo "$out" | sed 's/^/   /'
[ $rc = 0 ] && pass "exit 0" || fail "exit $rc: $out"
[ "$(cat $SG/agent_orchestrator.dump)" = "DUMP agent_orchestrator" ] && [ "$(cat $SG/forgejo.dump)" = "DUMP forgejo" ] && [ "$(cat $SG/globals.sql)" = GLOBALS ] && [ "$(cat $SG/vault.snap)" = SNAP ] && pass "both databases, the roles and the vault staged" || fail "stage: $(ls $SG)"
(cd $SG && sha256sum -c --quiet SHA256SUMS) && [ "$(stat -c %a $SG)" = 700 ] && pass "sums match, stage mode 700" || fail "sums or mode of $SG"
pw=$(cat $T/vault/pw); [ ${#pw} -ge 40 ] && ! grep -qf $T/vault/pw -F <<<"$out" && ! grep -qf $T/vault/pw -F $T/restic.log $T/bao.log && pass "password made (${#pw} chars), never printed, never on an argv" || fail "password: length ${#pw}, or printed"
grep -q 'argv: -r .*/restic backup .*'"$SG"' .*/srv/forgejo .*/etc/forgejo .*/etc/ao_app .*/srv/ao_hms/memory' $T/restic.log && pass "stage, Forgejo data and config, the install's config, the memory notes stored" || fail "backup argv: $(grep backup $T/restic.log)"
grep -q 'argv: .* forget .*--keep-daily 14 --keep-weekly 8 --prune' $T/restic.log && grep -q 'argv: .* check' $T/restic.log && pass "forget 14 daily, 8 weekly, prune; check" || fail "forget: $(grep forget $T/restic.log)"
[ "$(stat -c %a $ST)" = 644 ] && jq -e '.ok==true and .step=="done" and (.snapshot|startswith("snap")) and .offsite=="none"' $ST >/dev/null && pass "status ok, snapshot named, no off-box target: $(cat $ST)" || fail "status: $(cat $ST)"

echo "== 2. second run: no new password, no new repository"
run; [ $rc = 0 ] && [ "$(cat $T/vault/pw)" = "$pw" ] && ! grep -q '^init' $T/restic.log && pass "same password, no init" || fail "rc $rc, init or password changed"

echo "== 3. retention from the settings; a bad one refused before anything is stored"
echo 5 > $T/daily; echo 3 > $T/weekly; run
[ $rc = 0 ] && grep -q -- '--keep-daily 5 --keep-weekly 3' $T/restic.log && pass "settings 5 and 3 applied" || fail "settings not applied: $(grep forget $T/restic.log)"
for v in 0 x7; do echo $v > $T/daily; run
  [ $rc != 0 ] && [ ! -s $T/restic.log ] && jq -e '.ok==false and .step=="retention" and (.error|contains("backup_keep_daily"))' $ST >/dev/null && pass "keep '$v' refused, nothing stored: $(jq -r .error $ST)" || fail "keep '$v': rc $rc, $(cat $ST), restic: $(cat $T/restic.log)"
done; rm $T/daily $T/weekly

echo "== 4. off-box target: the same backup and retention; keys and password in the environment only"
echo '{"data":{"data":{"repository":"s3:https://s3.example/bucket","access_key_id":"AKIDTEST","secret_access_key":"SECRETTEST"}}}' > $T/vault/off; run
[ $rc = 0 ] && grep -q 'argv: -r s3:https://s3.example/bucket backup' $T/restic.log && grep -q 'argv: -r s3:https://s3.example/bucket forget .*--keep-daily 14 --keep-weekly 8' $T/restic.log && pass "off-box backup and forget" || fail "off-box: rc $rc $(cat $T/restic.log)"
grep -q 'env: pw=set key=AKIDTEST' $T/restic.log && ! grep -q 'SECRETTEST\|AKIDTEST' <(grep argv $T/restic.log) && ! grep -q 'SECRETTEST' <<<"$out" && pass "keys in the environment, not on an argv, not printed" || fail "keys leaked to argv or output"
jq -e '.ok==true and (.offsite|startswith("ok "))' $ST >/dev/null && pass "status names the off-box snapshot: $(jq -r .offsite $ST)" || fail "status: $(cat $ST)"
rm $T/vault/off

echo "== 5. a failed step stops before any forget; the status names it"
touch $T/fail_backup; run
[ $rc != 0 ] && ! grep -q forget $T/restic.log && jq -e '.ok==false and .step=="local"' $ST >/dev/null && pass "local store failed: nothing forgotten, status step local" || fail "rc $rc, $(cat $ST)"
rm $T/fail_backup; touch $T/fail_dump; run
[ $rc != 0 ] && [ ! -s $T/restic.log ] && jq -e '.ok==false and .step=="dumps"' $ST >/dev/null && pass "dump failed: nothing stored, status step dumps" || fail "rc $rc, $(cat $ST)"
finish
