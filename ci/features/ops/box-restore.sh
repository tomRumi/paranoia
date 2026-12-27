#!/usr/bin/env bash
# ci/features/ops/box-restore.sh : the nightly backup and its password alone rebuild a whole install (PAR-47). A filled install is backed up by the real ops/nightly-backup.sh and
# restored into an empty stand-in server by the real ops/restore.sh, ops/install.sh and ops/deploy.sh, with real Postgres. Stood in: vault, restic (it keeps and gives back files),
# systemd, podman and the parts ci/features/ops/lib/update-rig.sh stands in for.
#   testdb ci/features/ops/box-restore.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib/update-rig.sh"

STORE=$T/storage; RLOG=$T/restic.log; mkdir -p $STORE; : > $RLOG
PW=stand-in-password-4711

# the release: the rig's box, with Forgejo, memory and the two /run and /etc paths inside it
release() { # name digit
  mkrel $1 $2 healthy hms
  local R=$T/rel-$1
  cat >> $R/ops/instance.sh <<'EOF'
HMS_DIR=$RIG/hms FJ_DATA=$RIG/fj FJ_ETC=$RIG/fjetc FJ_DB=${RIG_DB}_fj
FORGEJO=$(rec_of AO_FORGEJO); ACCESS=$(sed -n s/^AO_ACCESS=//p ${AO_NIGHTLY_TEST_ROOT:-}$MARKER 2>/dev/null || true); ACCESS=${ACCESS:-local}; PROFILE=$(rec_of AO_PROFILE); PROFILE=${PROFILE:-product}
EOF
  sed -i 's#^UPDATE_CRED=.*#UPDATE_CRED=$RIG/cred/forgejo-read.cred#' $R/ops/backup-parts.sh
  sed -i 's#^RUN=/run/paranoia-restore/#RUN=$RIG/run/#' $R/ops/restore.sh
  : > $R/migrations/1_base.sql
  sed -i '/^\[ "\$1" = migrate \] || exit 0$/i \
[ "$*" != "image rebuild-missing" ] || { umask > $RIG/images-umask; exit 0; }\
[ "$1 $2 $3" != "image rebuild-missing --list" ] || { echo "build project-a"; echo "norecipe project-b: it has no recipe"; exit 0; }\
[ "$1" != migrate ] || psql -d $RIG_DB -tAc "select value from ao.settings where key = '"'"'paused'"'"'" > $RIG/paused-at-first-start' $R/bin/ao
  cat > $R/ops/openbao/bootstrap.sh <<'EOF'
[ -n "${BAO_RESTORE_SNAPSHOT:-}" ] || exit 0
mkdir -p $RIG/bao $RIG/seen
cp "$BAO_RESTORE_SNAPSHOT" $RIG/seen/vault.snap; cp "$BAO_RESTORE_KEY" $RIG/seen/seal.key; echo "$SEAL_KEY_ID" > $RIG/seen/seal.id
cp "$BAO_RESTORE_ADMIN/admin-role-id" "$BAO_RESTORE_ADMIN/admin-secret-id" $RIG/bao/
echo b-role > $RIG/bao/backup-role-id; echo b-secret > $RIG/bao/backup-secret-id
stat -c %a "$(dirname "$BAO_RESTORE_SNAPSHOT")/../../../../.." > $RIG/seen/work-mode
EOF
  cat > $R/ops/memory/install.sh <<'EOF'
R=$(cd "$(dirname "$0")/../.." && pwd); cp $R/bin/hms $RIG/rootbin/hms
mkdir -p $RIG/etc/bootstrap $RIG/hms; [ -d $RIG/hms/memory ] || [ -z "${HMS_WIKI:-}" ] || cp -a "$HMS_WIKI" $RIG/hms/memory
EOF
  echo '[ ! -e $RIG/state/backup/ao.held ] || : > $RIG/held-before-the-timer' >> $R/ops/install-backup.sh
}

# the tools the backup and the restore call that are not the rig's
tools() {
  local p=$RIG/path
  cat > $p/restic <<EOF
#!/usr/bin/env bash
STORE=$STORE LOG=$RLOG PW=$PW
EOF
  cat >> $p/restic <<'EOF'
repo=${RESTIC_REPOSITORY:-}; [ "$1" != -r ] || { repo=$2; shift 2; }
echo "$repo $*" >> $LOG
[[ " $* " != *"$PW"* ]] || { echo "the password is on the command line" >&2; exit 9; }
[ "${RESTIC_PASSWORD:-}" = $PW ] || { echo "wrong password" >&2; exit 1; }
d=$STORE/$(md5sum <<<"$repo" | cut -c1-8); cmd=$1; shift
host="" tags=() target="" inc="" exc="" rest=()
while [ $# -gt 0 ]; do case $1 in
  --host) host=$2; shift 2;; --tag) tags+=("$2"); shift 2;; --target) target=$2; shift 2;; --include) inc=$2; shift 2;; --exclude) exc=$2; shift 2;;
  --keep-daily|--keep-weekly) shift 2;; --*) shift;; *) rest+=("$1"); shift;; esac; done
case $cmd in
  cat) [ -d $d ];;
  init) mkdir -p $d;;
  backup)
    n=$(($(ls $d | wc -l) + 1)); id=snap000$n; mkdir -p $d/$id/tree
    for p in "${rest[@]}"; do s=${p#"${AO_NIGHTLY_TEST_ROOT:-}"}; mkdir -p "$d/$id/tree$(dirname "$s")"; cp -a "$p" "$d/$id/tree$s"; done
    jq -n --arg id $id --arg t "2026-12-0${n}T03:20:00Z" '{short_id:$id, time:$t, tags:$ARGS.positional}' --args "${tags[@]}" > $d/$id/meta.json
    jq -nc --arg id $id '{message_type:"summary", snapshot_id:$id}';;
  snapshots) cat $d/*/meta.json | jq -s .;;
  dump) cat "$d/${rest[0]}/tree${rest[1]}";;
  restore)
    t=$d/${rest[0]}/tree
    if [ -n "$inc" ]; then mkdir -p "$target$(dirname "$inc")"; cp -a "$t$inc" "$target$inc"; else cp -a "$t/." "$target/"; rm -rf "$target$exc"; fi;;
  forget|check) ;;
  *) exit 1;;
esac
EOF
  cat > $p/bao <<'EOF'
#!/usr/bin/env bash
case "$*" in
  "write -field=token "*) echo token;;
  "operator raft snapshot save "*) echo "the vault: secrets and connectors' logins" > "${@: -1}";;
  "kv get -field=restic_password "*) echo stand-in-password-4711;;
  "kv get -format=json agent_orchestrator/credentials/backup-offsite") echo '{"data":{"data":{"repository":"offbox","access_key_id":"k","secret_access_key":"s"}}}';;
  *) exit 1;;
esac
EOF
  cat > $p/systemd-creds <<'EOF'
#!/usr/bin/env bash
v=$1; shift 2; cp "$1" "$2"
EOF
  chmod +x $p/restic $p/bao $p/systemd-creds
  mkstub $p/id 'case "$*" in -u) echo 0;; *ao_ci*) exit 1;; "-u "*) echo 990;; "-nG "*) echo "ao_app systemd-journal";; "ao"*) exit 0;; *) exec /usr/bin/id "$@";; esac'
}

# a server's vault configuration, under a test root
server_root() { mkdir -p $1/etc/openbao $1/etc/credstore.encrypted $1/var/lib; echo 'seal "static" { current_key_id = "ao-static-1" }' | sed 's/{ /{\n  /; s/ }/\n}/' > $1/etc/openbao/openbao.hcl; echo THE-SEAL-KEY > $1/etc/credstore.encrypted/openbao-static-key.cred; }
nightly() { RC=0; OUT=$(AO_NIGHTLY_TEST_ROOT=$1 bash $T/rel-a/ops/nightly-backup.sh 2>&1) || RC=$?; }
restore() { rig_receive a; RC=0; OUT=$(AO_DEPLOY_TEST_LOCKDIR=$RIG/lock bash $T/rel-${REL:-a}/ops/restore.sh "$@" 2>&1) || RC=$?; }
sql() { psql -d "$1" -qtA -v ON_ERROR_STOP=1 -c "$2"; }
check() { if eval "$2" >/dev/null 2>&1; then pass "$1"; else fail "$1"; show 25; fi; }

psql -d postgres -qtAc "select 1 from pg_roles where rolname='git'" | grep -q 1 || psql -d postgres -qc 'CREATE ROLE git LOGIN'

# ---------- the old server: filled ----------
RIG_N=0; rig_new s; release a 1; tools
DB1=$RIG_DB; OLD=$T/old; O=$OLD$RIG; RIG_DBS="$RIG_DBS ${DB1}_fj"
sql $DB1 "DROP TABLE ao.settings; CREATE TABLE ao.settings(key text PRIMARY KEY, value jsonb NOT NULL, updated_by bigint, updated_at timestamptz NOT NULL DEFAULT now());
  INSERT INTO ao.settings(key,value) VALUES ('ntfy_url','\"http://old-server:2586\"'); INSERT INTO ao.cards VALUES (3,'the restored card')"
sql postgres "CREATE DATABASE ${DB1}_fj"; sql ${DB1}_fj "CREATE TABLE public.repository(name text); INSERT INTO public.repository VALUES ('forgejo-repo'); ALTER TABLE public.repository OWNER TO git"
server_root $OLD
mkdir -p $O/{etc,bao,state/backup,app/git,app/artifacts/card-3,app/skills,hms/memory/facts,fj/repos,fjetc/secrets,live/current/broker/connectors/mine,cred}
printf 'AO_ACCESS=tailscale\nAO_PROFILE=product\nAO_OLLAMA=no\nAO_FORGEJO=yes\nAO_MEMORY=yes\nAO_SRC_REPO=own/source\n' > $O/etc/instance.env
echo bad.example > $O/etc/never-hosts; echo "a note of the owner's" > $O/etc/owner-note; echo OLD-APP-ENV=1 > $O/etc/app.env
for f in admin-role-id admin-secret-id backup-role-id backup-secret-id; do echo $f-value > $O/bao/$f; done
rev_of a > $O/state/deployed.ao_app
git init -q --bare $O/app/git/project.git; git -C $O/app/git/project.git symbolic-ref HEAD refs/heads/the-projects-branch
echo "a card's file" > $O/app/artifacts/card-3/shot.txt; echo "a skill" > $O/app/skills/skill.md; echo "a memory note" > $O/hms/memory/facts/note.md
echo forgejo-object > $O/fj/repos/object; echo THE-FORGEJO-SECRET > $O/fjetc/secrets/SECRET_KEY; echo "ROOT_URL = old" > $O/fjetc/app.ini
printf '#!/bin/sh\n' > $O/live/current/broker/connectors/mine/connector; chmod +x $O/live/current/broker/connectors/mine/connector
echo the-update-login > $O/cred/forgejo-read.cred

nightly $OLD; WHOLE=snap0001
check "the old server's nightly backup is whole" '[ $RC = 0 ]'
mv $O/app/skills $T/skills.away; nightly $OLD; mv $T/skills.away $O/app/skills
check "a later night with a part missing is not ok" '[ $RC != 0 ] && grep -q "missing from this backup: skills" <<<"$OUT"'

# ---------- the old server is gone; an empty one with the same names ----------
sql postgres "DROP DATABASE $DB1 WITH (FORCE)"; sql postgres "DROP DATABASE ${DB1}_fj WITH (FORCE)"
rm -rf $RIG; RIG_N=0; rig_new s; tools; sql $RIG_DB "DROP SCHEMA ao CASCADE"; rm -f $RIG/etc/never-hosts
sql postgres "CREATE DATABASE ${RIG_DB}_fj OWNER git"
mkdir -p $RIG/{fj,fjetc/secrets}; echo "ROOT_URL = new" > $RIG/fjetc/app.ini; echo fresh > $RIG/fjetc/secrets/SECRET_KEY
CREDS=$T/creds; printf 'repository=offbox\npassword=%s\naccess_key_id=k\nsecret_access_key=s\n' $PW > $CREDS; chmod 600 $CREDS
: > $RLOG
untouched() { [ ! -e $RIG/etc/instance.env ] && [ ! -e $RIG/state/backup/ao.held ] && [ ! -e $RIG/seen ]; }

chmod 644 $CREDS; restore --credentials $CREDS; chmod 600 $CREDS
check "a credentials file others can read is refused" '[ $RC != 0 ] && grep -q "chmod 600" <<<"$OUT" && untouched'
restore --credentials $CREDS
check "an incomplete newest snapshot is refused, naming the missing part and the newest whole one" '[ $RC != 0 ] && grep -q "lacks: .*skills" <<<"$OUT" && grep -q -- "--snapshot $WHOLE" <<<"$OUT" && untouched'
release old 2; rm $T/rel-old/migrations/1_base.sql
REL=old restore --credentials $CREDS --snapshot $WHOLE
check "an older release is refused" '[ $RC != 0 ] && grep -q "older than the one that ran" <<<"$OUT" && untouched'
: > $RIG/etc/app.env; restore --credentials $CREDS --snapshot $WHOLE; rm $RIG/etc/app.env
check "a server with an install on it is refused" '[ $RC != 0 ] && grep -q "there is an install on this server" <<<"$OUT" && untouched'

S=$STORE/$(md5sum <<<offbox | cut -c1-8)   # a copy of the whole snapshot, said to be of a dev box
cp -a $S/$WHOLE $S/snapdev; m=$S/snapdev/tree/var/backups/paranoia/ao/stage/manifest.json; jq '.profile="devbox"' $m > $T/m && cp $T/m $m
restore --credentials $CREDS --snapshot snapdev
check "a dev box without the CI user's key is refused" '[ $RC != 0 ] && grep -q -- "--ci-key" <<<"$OUT" && untouched'
rm -rf $S/snapdev
restore --credentials $CREDS --snapshot $WHOLE --access tailscale
check "tailnet access asked for without a tailnet or a key is refused" '[ $RC != 0 ] && grep -q "on no tailnet" <<<"$OUT" && untouched'

# ---------- a stop half way, then the same command ----------
export RIG_STOP_AT=layout; restore --credentials $CREDS --snapshot $WHOLE; unset RIG_STOP_AT
check "a stop says that the same command goes on" '[ $RC != 0 ] && grep -q "The same command again goes on" <<<"$OUT"'
check "a stop leaves no clear copy and keeps the hold" '[ ! -e $RIG/state/restore/work ] && [ ! -e $RIG/run/ao ] && [ -e $RIG/state/backup/ao.held ]'
other() { restore --credentials $CREDS --snapshot snapzzz; [ $RC != 0 ] && grep -q "holds parts of snapshot $WHOLE" <<<"$OUT" && ! grep -q "CAME BACK" <<<"$OUT" && [ "$(cat $RIG/state/restore/snapshot)" = $WHOLE ]; }
check "after a stop before the data, another snapshot is refused" other
export RIG_STOP_AT=export; restore --credentials $CREDS; unset RIG_STOP_AT
check "a second stop, after the data is back" '[ $RC != 0 ] && [ -e $RIG/state/restore/loaded ]'
check "after the data is back, another snapshot is refused and the record stays" other
restore --credentials $CREDS --snapshot $WHOLE
check "the same command finishes the restore" '[ $RC = 0 ] && grep -q "CAME BACK" <<<"$OUT"'

# ---------- every part is back (A1) ----------
check "database: the cards" '[ "$(sql $RIG_DB "select title from ao.cards where id=3")" = "the restored card" ]'
check "Pause was on before the app's first start" '[ "$(cat $RIG/paused-at-first-start)" = true ] && [ "$(sql $RIG_DB "select value from ao.settings where key='\''paused'\''")" = true ]'
check "vault: snapshot, seal key and its id, root's logins" 'grep -q "the vault" $RIG/seen/vault.snap && grep -q THE-SEAL-KEY $RIG/seen/seal.key && grep -qx ao-static-1 $RIG/seen/seal.id && grep -qx admin-role-id-value $RIG/bao/admin-role-id'
check "projects' repositories" '[ "$(git -C $RIG/app/git/project.git symbolic-ref HEAD)" = refs/heads/the-projects-branch ]'
check "cards' files and skills" 'grep -q "card.s file" $RIG/app/artifacts/card-3/shot.txt && grep -q "a skill" $RIG/app/skills/skill.md'
check "Forgejo: database, files and secrets, with this server's app.ini" '[ "$(sql ${RIG_DB}_fj "select name from public.repository")" = forgejo-repo ] && grep -q forgejo-object $RIG/fj/repos/object && grep -q THE-FORGEJO-SECRET $RIG/fjetc/secrets/SECRET_KEY && [ $(stat -c %a $RIG/fjetc/secrets/SECRET_KEY) = 640 ] && grep -q new $RIG/fjetc/app.ini'
check "Forgejo is stopped while its database is loaded" 'grep -q "^stop forgejo.service" $RIG/systemctl.log && grep -q "^start forgejo.service" $RIG/systemctl.log'
check "memory notes" 'grep -q "a memory note" $RIG/hms/memory/facts/note.md'
check "the owner's own connector is installed" '[ -x $RIG/live/current/broker/connectors/mine/connector ] && grep -qx mine $RIG/state/connectors.ao_app'
check "settings folder: the never list, the owner's file and choices, not the old app.env" 'grep -qx bad.example $RIG/etc/never-hosts && grep -q "note of the owner" $RIG/etc/owner-note && grep -qx AO_SRC_REPO=own/source $RIG/etc/instance.env && ! grep -q OLD-APP-ENV $RIG/etc/app.env'
check "the update button's login" 'grep -q the-update-login $RIG/cred/forgejo-read.cred'
check "a tailnet install restores without a tailnet, and says so" 'grep -qx AO_ACCESS=local $RIG/etc/instance.env && grep -q "on none: it is restored with local access" <<<"$OUT" && grep -q "name and address on the tailnet" <<<"$OUT"'
check "missing project images are built in their own unit, those without a recipe are named" 'grep -q "restore.sh.*images" $RIG/queued && grep -q "the image of project-b" <<<"$OUT"'
check "the end says what is left: Pause, accept, addresses, phone" 'grep -q "turn Pause off" <<<"$OUT" && grep -q "restore.sh accept" <<<"$OUT" && grep -q "ntfy_url (Settings): http://old-server" <<<"$OUT" && grep -q "phone" <<<"$OUT"'
# ---------- the clear copies (A2) ----------
check "no clear copy is left, and the unpacked snapshot was root's alone" '[ ! -e $RIG/state/restore/work ] && [ ! -e $RIG/run/ao ] && [ "$(cat $RIG/seen/work-mode)" = 700 ] && ! grep -rq THE-SEAL-KEY $RIG/state $RIG/etc $RIG/app'
check "the password is not printed" '! grep -q $PW <<<"$OUT"'

# ---------- the images (seen on a real machine, 2026-12-27: the proxy could not read the list of hosts a build may reach) ----------
REST=$OUT; restore images
check "the image builds write files that others may read" '[ $RC = 0 ] && [ "$(cat $RIG/images-umask)" = 0022 ]'
OUT=$REST

# ---------- the storage is only read until the owner accepts (A5) ----------
check "the hold is there before the backup's timer" '[ -e $RIG/held-before-the-timer ]'
check "the restore only reads the storage, without a lock" 'grep -q "^offbox restore --no-lock" $RLOG && ! grep "^offbox " $RLOG | grep -qvE "^offbox (snapshots|dump|restore) --no-lock"'
restore --credentials $CREDS
check "a second restore of a restored server is refused" '[ $RC != 0 ] && grep -q "restored already" <<<"$OUT"'
NEW=$T/new; server_root $NEW; mkdir -p $NEW$(dirname $RIG); ln -s $RIG $NEW$RIG
: > $RLOG; nightly $NEW
check "before accept the nightly backup writes this disk only, and says how to accept" '[ $RC = 0 ] && ! grep -q "^offbox " $RLOG && [ "$(jq -r .offsite $NEW/var/lib/paranoia/backup/ao.json)" = held ] && jq -r .accept $NEW/var/lib/paranoia/backup/ao.json | grep -q "restore.sh accept"'
restore accept
check "accept removes the hold" '[ $RC = 0 ] && [ ! -e $RIG/state/backup/ao.held ]'
: > $RLOG; nightly $NEW
check "after accept the next nightly backup saves to the storage" '[ $RC = 0 ] && grep -q "^offbox backup" $RLOG'

# ---------- the installer's own steps the rig cuts out, and the guide (A4) ----------
check "a restore gets a new notification token and imports no config for it" 'grep -q "has_tok = no \] || \[ -n \"\$RCFG\$RDATA\" \]; }; then" ops/install.sh && ! grep -q "RCFG=\$RDATA" ops/install.sh'
usage=$(sed -n 's/.*echo "usage: restore.sh \([^"]*\)".*/\1/p' ops/restore.sh)
for o in $(grep -oE -- '--[a-z-]+' <<<"$usage" | sort -u); do
  check "the guide names $o" 'grep -q -- "'"$o"'" <(sed -n "/^## 6\./,/^## 7\./p" docs/install.md)'
done
check "the guide gives the restore and accept commands" 'sed -n "/^## 6\./,/^## 7\./p" docs/install.md | grep -q "ops/restore.sh accept"'
finish
