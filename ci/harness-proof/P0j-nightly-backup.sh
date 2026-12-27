#!/usr/bin/env bash
# Proof 0j: ops/nightly-backup.sh (review 2026-12-12 B1). With stand-ins for sudo (psql, pg_dump, pg_dumpall), bao and restic under a test root:
#   1. a first run stages both databases, the roles and the vault snapshot (root-only, with their sums), makes the repositories' password once (create-only, never printed),
#      stores the stage and the trees in the local repository and forgets by 14 daily and 8 weekly; the status says ok, with the snapshot, and "none" off the box
#   2. a second run makes no new password and no new repository
#   3. the retention comes from the instance settings; a setting that is not a whole number of at least 1 is refused before anything is stored or forgotten, the status names it
#   4. an off-box target declared as the credential backup-offsite gets the same backup and retention; its keys and the password travel in the environment, never on an argv
#   5. a step that fails (a dump, the local store) stops the run before any forget, nonzero, and the status names the step
#   6. each needed part taken away in turn: not ok, the part is named, what is there is stored and nothing forgotten; a part the install has not chosen is not reported
#   7. the seal key and root's vault logins are clear only in root-only files while a run lasts: none is left after a good run, a failed one or a killed one, none on an argv or in the output
#   8. held (a restored install not yet accepted): this disk only, not one call to the off-box target; accepted, the next run saves there
#   9. a file that is gone while restic reads does not fail the night; one that is still there and could not be read does
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT; export AO_NIGHTLY_TEST_ROOT=$T/r P=$T; mkdir -p $T/bin $T/vault; COMMIT=$(printf 'a%.0s' {1..40})
# a filled install under the test root; the values are made up
box() {
  local r=$T/r; rm -rf $r; mkdir -p $r/srv/forgejo/repos $r/etc/forgejo $r/etc/ao_app $r/srv/ao_hms/memory $r/srv/ao_app/{git,artifacts,skills} $r/root/openbao $r/etc/openbao $r/etc/credstore.encrypted $r/var/lib/paranoia $r/srv/ao_broker/connectors/claude $r/srv/ao_broker/connectors/mine
  echo REPO > $r/srv/forgejo/repos/x; echo INI > $r/etc/forgejo/app.ini; printf 'AO_FORGEJO=yes\nAO_MEMORY=yes\n' > $r/etc/ao_app/instance.env; echo NOTE > $r/srv/ao_hms/memory/n.md
  echo 'current_key_id = "ao-static-1"' > $r/etc/openbao/openbao.hcl; echo SEALKEY-CLEAR > $r/etc/credstore.encrypted/openbao-static-key.cred; echo READLOGIN-CLEAR > $r/etc/credstore.encrypted/paranoia-forgejo-read.cred; chmod 0400 $r/etc/credstore.encrypted/*
  for n in admin-role-id admin-secret-id backup-role-id backup-secret-id; do echo ROOTLOGIN-CLEAR-$n > $r/root/openbao/$n; chmod 0400 $r/root/openbao/$n; done
  echo $COMMIT > $r/var/lib/paranoia/deployed.ao_app
  for n in claude mine; do printf '#!/bin/sh\n' > $r/srv/ao_broker/connectors/$n/connector; chmod +x $r/srv/ao_broker/connectors/$n/connector; done
}
box
cat > $T/bin/sudo <<'S'
#!/bin/bash
shift 2; c=$1; shift; echo "$c $*" >> $P/sudo.log
case $c in
  psql) case "$*" in *backup_keep_daily*) cat $P/daily 2>/dev/null || true;; *backup_keep_weekly*) cat $P/weekly 2>/dev/null || true;; *pg_database*) [ -e $P/no_forgejo_db ] || echo 1;; *schema_version*) echo 770;; esac;;
  pg_dump) [ ! -e $P/fail_dump ] || exit 3; echo "DUMP ${*: -1}";;
  pg_dumpall) echo GLOBALS;;
esac
S
cat > $T/bin/bao <<'S'
#!/bin/bash
echo "$*" >> $P/bao.log
[ ! -e $P/bao.fail ] || exit 1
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
# what a run has in the clear at the moment restic reads it: each file with its mode and its folder's
[ $3 != backup ] || { k=$P/r/run/paranoia-backup/ao; find $k -type f -exec stat -c '%a %n' {} + | sort > $P/keys.seen; stat -c '%a' $k ${k%/*} >> $P/keys.seen; grep -rh CLEAR $k > $P/keys.text; find $P/r -type f -perm /077 -exec grep -l 'CLEAR' {} + > $P/open.seen; true; }
case $3 in
  cat) [ -e $m ];; init) echo init >> $P/restic.log; touch $m;;
  backup) [ ! -e $P/fail_backup ] || exit 1; [ ! -e $P/kill_backup ] || { kill -TERM $PPID; exit 1; }
    if [ -e $P/unread ]; then echo '{"message_type":"error","error":{},"during":"archival","item":"'"$(cat $P/unread)"'"}' >&2; echo '{"message_type":"summary","snapshot_id":"snapU"}'; exit 3; fi
    echo '{"message_type":"summary","snapshot_id":"snap'$RANDOM'"}';;
  forget|check) ;;
esac
S
cat > $T/bin/systemd-creds <<'S'
#!/bin/bash
[ "$1" = decrypt ] && cat "$3" > "$4"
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
A=$(grep 'argv: .* backup ' $T/restic.log); miss=""; for p in "$SG" /run/paranoia-backup/ao /srv/ao_app/git /srv/ao_app/artifacts /srv/ao_app/skills /etc/ao_app /srv/forgejo /etc/forgejo /srv/ao_hms/memory /srv/ao_broker/connectors/mine; do [[ $A = *"$p"* ]] || miss="$miss $p"; done
[ -z "$miss" ] && [[ $A != *connectors/claude* ]] && jq -e --arg c $COMMIT '.commit==$c and .schema==770 and (.parts|length)==14 and all(.parts[]; .=="stored") and .connectors==["mine"]' $SG/manifest.json >/dev/null && pass "every part stored and listed in the manifest; the release's connectors are not" || fail "parts: missing from the argv:$miss; $(cat $SG/manifest.json)"
grep -q 'argv: .* forget .*--group-by host --keep-daily 14 --keep-weekly 8 --prune' $T/restic.log && grep -q 'argv: .* check' $T/restic.log && pass "forget 14 daily, 8 weekly, prune; check" || fail "forget: $(grep forget $T/restic.log)"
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
[ $rc = 0 ] && grep -q 'argv: -r s3:https://s3.example/bucket backup' $T/restic.log && grep -q 'argv: -r s3:https://s3.example/bucket forget .*--group-by host --keep-daily 14 --keep-weekly 8' $T/restic.log && pass "off-box backup and forget" || fail "off-box: rc $rc $(cat $T/restic.log)"
grep -q 'env: pw=set key=AKIDTEST' $T/restic.log && ! grep -q 'SECRETTEST\|AKIDTEST' <(grep argv $T/restic.log) && ! grep -q 'SECRETTEST' <<<"$out" && pass "keys in the environment, not on an argv, not printed" || fail "keys leaked to argv or output"
jq -e '.ok==true and (.offsite|startswith("ok "))' $ST >/dev/null && pass "status names the off-box snapshot: $(jq -r .offsite $ST)" || fail "status: $(cat $ST)"
rm $T/vault/off

echo "== 5. a failed step stops before any forget; the status names it"
touch $T/fail_backup; run
[ $rc != 0 ] && ! grep -q forget $T/restic.log && jq -e '.ok==false and .step=="local"' $ST >/dev/null && pass "local store failed: nothing forgotten, status step local" || fail "rc $rc, $(cat $ST)"
rm $T/fail_backup; touch $T/fail_dump; run
[ $rc != 0 ] && [ ! -s $T/restic.log ] && jq -e '.ok==false and .step=="dumps"' $ST >/dev/null && pass "dump failed: nothing stored, status step dumps" || fail "rc $rc, $(cat $ST)"
rm $T/fail_dump
echo "== 6. each needed part taken away in turn: not ok, named, the rest stored, nothing forgotten"
# gone <words the status must name> <command that takes the part away, run in the test root>
gone() {
  box; (cd $T/r && eval "$2"); run
  [ $rc != 0 ] && jq -e --arg w "missing from this backup: $1" '.ok==false and .step=="parts" and (.error|startswith($w))' $ST >/dev/null && grep -q 'argv: .* backup .*--tag incomplete' $T/restic.log && ! grep -q 'argv: .* forget' $T/restic.log \
    && pass "$1: $(jq -r .error $ST)" || fail "$1: rc $rc, $(cat $ST), restic: $(cat $T/restic.log)"
}
gone "vault seal key" 'rm etc/credstore.encrypted/openbao-static-key.cred'
gone "root's vault logins" 'rm -f root/openbao/admin-secret-id'
gone "projects' repositories" 'rmdir srv/ao_app/git'
gone "cards' files" 'rmdir srv/ao_app/artifacts'
gone "skills repository" 'rmdir srv/ao_app/skills'
gone "release record" 'rm var/lib/paranoia/deployed.ao_app'
gone "Forgejo" 'rm -r srv/forgejo'
gone "memory notes" 'rm -r srv/ao_hms/memory'
touch $T/no_forgejo_db; gone "Forgejo (no database forgejo)" :; rm $T/no_forgejo_db
box; run; rm -r $T/r/srv/ao_broker/connectors/mine; run
[ $rc != 0 ] && jq -e '.error|startswith("missing from this backup: own connectors (mine")' $ST >/dev/null && pass "a connector recorded and gone: $(jq -r .error $ST)" || fail "connector: rc $rc, $(cat $ST)"
for c in 'rm root/openbao/backup-secret-id:vault snapshot' ':app database'; do
  box; (cd $T/r && eval "${c%%:*}:") >/dev/null 2>&1; [ "${c#*:}" != "app database" ] || touch $T/fail_dump; [ "${c#*:}" != "vault snapshot" ] || printf 'exit 1\n' > $T/bao.fail; run; rm -f $T/fail_dump $T/bao.fail
  [ $rc != 0 ] && jq -e --arg w "missing from this backup: ${c#*:}" '.ok==false and (.error|startswith($w))' $ST >/dev/null && pass "${c#*:}: $(jq -r .error $ST)" || fail "${c#*:}: rc $rc, $(cat $ST)"
done
box; rm -r $T/r/srv/forgejo $T/r/etc/forgejo $T/r/srv/ao_hms; printf 'AO_FORGEJO=no\nAO_MEMORY=no\n' > $T/r/etc/ao_app/instance.env; rm $T/r/etc/credstore.encrypted/paranoia-forgejo-read.cred; touch $T/no_forgejo_db; run
[ $rc = 0 ] && jq -e '(.parts|keys|index("forgejo") or index("memory") or index("updatecred"))|not' $SG/manifest.json >/dev/null && pass "parts not chosen are not reported" || fail "not chosen: rc $rc, $(cat $ST), $(cat $SG/manifest.json)"
rm $T/no_forgejo_db

echo "== 7. clear copies: root-only while a run lasts, gone after it however it ends, never on an argv or in the output"
# left: files under the test root that hold a clear value and are not where the install itself keeps it
left() { grep -rl CLEAR $T/r 2>/dev/null | grep -v "^$T/r/root/openbao/\|^$T/r/etc/credstore.encrypted/" || true; }
box; run
[ $rc = 0 ] && [ "$(grep -c '^\(400\|600\) ' $T/keys.seen)" = 5 ] && [ "$(grep -c '^700$' $T/keys.seen)" = 2 ] && [ ! -s $T/open.seen ] && grep -q SEALKEY-CLEAR $T/keys.text && grep -q READLOGIN-CLEAR $T/keys.text && pass "during a run: 5 files in root-only folders, nothing with a clear value readable by others" || fail "during: $(cat $T/keys.seen), open: $(cat $T/open.seen)"
[ -z "$(left)" ] && [ ! -e $T/r/run/paranoia-backup/ao ] && ! grep -q CLEAR <<<"$out" && ! grep -q CLEAR $T/restic.log $T/bao.log $T/sudo.log && pass "after a good run: no clear copy; none in the output or on an argv" || fail "left: $(left)"
touch $T/fail_backup; run; rm $T/fail_backup
[ $rc != 0 ] && [ -z "$(left)" ] && [ ! -e $T/r/run/paranoia-backup/ao ] && pass "after a run that failed halfway: no clear copy" || fail "rc $rc, left: $(left)"
touch $T/kill_backup; run; rm $T/kill_backup
[ $rc != 0 ] && [ -z "$(left)" ] && pass "after a run that was stopped (TERM): no clear copy" || fail "rc $rc, left: $(left)"
mkdir -p $T/r/run/paranoia-backup/ao; echo SEALKEY-CLEAR > $T/r/run/paranoia-backup/ao/seal.key; echo x7 > $T/daily; run; rm $T/daily
[ -z "$(left)" ] && pass "what a run killed outright left is removed by the next run, one that stops early too" || fail "left: $(left)"

echo "== 8. held: this disk only, not one call to the off-box target; accepted, it saves there"
box; echo '{"data":{"data":{"repository":"s3:https://s3.example/bucket","access_key_id":"AKIDTEST","secret_access_key":"SECRETTEST"}}}' > $T/vault/off
mkdir -p $T/r/var/lib/paranoia/backup; : > $T/r/var/lib/paranoia/backup/ao.held; run
[ $rc = 0 ] && grep -q 'argv: .*/restic backup ' $T/restic.log && ! grep -q 's3\.example\|AKIDTEST' $T/restic.log && jq -e '.ok==true and .held==true and .offsite=="held"' $ST >/dev/null && pass "held: $(cat $ST)" || fail "held: rc $rc, $(cat $ST), $(cat $T/restic.log)"
rm $T/r/var/lib/paranoia/backup/ao.held; run
[ $rc = 0 ] && grep -q 'argv: -r s3:https://s3.example/bucket backup ' $T/restic.log && jq -e '.held==false' $ST >/dev/null && pass "accepted: saved off the box again" || fail "accepted: rc $rc, $(cat $T/restic.log)"
rm $T/vault/off

echo "== 9. a file deleted while restic reads does not fail the night; one still there does"
box; echo $T/r/srv/ao_app/artifacts/gone-by-now > $T/unread; run
[ $rc = 0 ] && grep -q 'argv: .* forget' $T/restic.log && pass "vanished file: ok" || fail "vanished: rc $rc, $(cat $ST)"
echo $T/r/srv/forgejo/repos/x > $T/unread; run
[ $rc != 0 ] && ! grep -q 'argv: .* forget' $T/restic.log && jq -e '.error|startswith("could not read ")' $ST >/dev/null && pass "unreadable file: $(jq -r .error $ST)" || fail "unreadable: rc $rc, $(cat $ST)"
rm $T/unread
finish
