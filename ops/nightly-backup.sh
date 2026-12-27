#!/usr/bin/env bash
# ops/nightly-backup.sh : the nightly backup, as root on the box (paranoia-backup.timer): what a rebuilt box needs back, in one restic repository on this disk and, when the owner has
# declared an off-box target, in a second one off the box, both with one retention. It is not ops/backup.sh, the rollback point a deploy takes of the ao schema and the binaries.
# What: every part of ops/backup-parts.sh, the list ops/restore.sh reads too: with the repositories' password alone it rebuilds the install. The dumps and the manifest are staged in
# $STAGE (root-only, replaced each night). The seal key, root's vault logins and the update login go into the snapshot in the clear (restic encrypts it): their copies are in
# $KEYS (memory, root-only), removed when the run ends however it ends, and at the next run's start.
# A needed part that is not there: what is there is stored (tagged incomplete), the status is not ok and names it, and nothing old is forgotten.
# Held (a restored install the owner has not accepted, $HELD): this disk only; nothing is read from or written to the off-box target.
# Retention: the instance settings backup_keep_daily and backup_keep_weekly (ao.settings; 14 and 8 when not set), applied to both repositories by restic forget --prune.
# Secrets, all in the vault, read through AppRole backup (ops/openbao/backup.hcl): the repositories' password, agent_orchestrator/services/backup field restic_password, made by the
# first run (create-only: never replaced); the owner keeps a copy off the box, as a restore after the loss of the box needs it. The off-box target is the credential backup-offsite
# (Integrations → Credentials; fields repository, access_key_id, secret_access_key). None declared: this disk only, and the status says so.
# The outcome is $STATUS (JSON: at, ok, step, error, snapshot, offsite, held, accept; mode 644, no secret in it), which the app's backup alert reads. A failed step stops the run before any forget.
# Only ci/harness-proof/P0j-nightly-backup.sh sets AO_NIGHTLY_TEST_ROOT (a directory standing in for /, every path below it; the tools are stand-ins on its PATH).
set -euo pipefail; umask 077
R=${AO_NIGHTLY_TEST_ROOT:-}
REL=$(cd "$(dirname "$0")/.." && pwd)
. "$REL/ops/pins.txt"; . "$REL/ops/instance.sh"; . "$REL/ops/backup-parts.sh"
# a test root has its own recorded choices
[ -z "$R" ] || { MARKER=$R$ETC/instance.env; FORGEJO=$(rec_of AO_FORGEJO); MEMORY=$(rec_of AO_MEMORY); }
BASE=$R/var/backups/paranoia/$INST_LABEL STAGE=$R$STAGE_DIR REPO=$R/var/backups/paranoia/$INST_LABEL/restic KEYS=$R$KEYS_DIR
STATUS=$R/var/lib/paranoia/backup/$INST_LABEL.json
export BAO_ADDR=http://127.0.0.1:$BAO_PORT
step=start offsite=none snap="" held=false

status() { # ok error
  install -d -m 0755 "${STATUS%/*}"
  jq -n --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --argjson ok "$1" --arg step "$step" --arg error "$2" --arg snapshot "$snap" --arg offsite "$offsite" --argjson held "$held" --arg accept "sudo $REL/ops/restore.sh accept" \
    '{at:$at, ok:$ok, step:$step, error:$error, snapshot:$snapshot, offsite:$offsite, held:$held} + (if $held then {accept:$accept} else {} end)' > "$STATUS.new"
  chmod 0644 "$STATUS.new"; mv -f "$STATUS.new" "$STATUS"; : > "$BASE/stated"
}
die() { echo "nightly-backup: $step: $1"; status false "$1"; exit 1; }
install -d -m 0700 "$BASE"; rm -f "$BASE/stated"
# a step that fails without its own words (set -e) is stated here; die (also inside a $(...)) has stated it already
trap 'rc=$?; rm -rf "${CLEAR:-}"; [ $rc = 0 ] || [ -f "$BASE/stated" ] || { echo "nightly-backup: $step failed (exit $rc)"; status false "the step failed (exit $rc), see journalctl -u paranoia-backup"; }' EXIT
trap 'exit 143' TERM; trap 'exit 130' INT; trap 'exit 129' HUP
exec 9>"$BASE/lock"; flock -n 9 || { echo "nightly-backup: another run holds $BASE/lock"; exit 1; }
CLEAR=$KEYS; rm -rf "$KEYS"   # what a run that was killed outright left
[ ! -e "$R$HELD" ] || held=true

step=retention
pg() { sudo -u postgres psql -p "$PG_PORT" -d "$1" -XAtqc "$2"; }
keep() { # setting default
  local v; v=$(apg -X -c "SELECT value #>> '{}' FROM ao.settings WHERE key='$1'") || die "cannot read $1 from ao.settings"
  v=${v:-$2}; case $v in ''|*[!0-9]*|0) die "$1 must be a whole number of at least 1, got '$v'. Nothing was backed up or removed.";; esac
  echo "$v"
}
DAILY=$(keep backup_keep_daily 14); WEEKLY=$(keep backup_keep_weekly 8)

step=dumps
rm -rf "$STAGE"; install -d -m 0700 "$STAGE"
sudo -u postgres pg_dump -p "$PG_PORT" -Fc "$DB" > "$STAGE/$DB.dump" || die "missing from this backup: app database (pg_dump failed). Nothing was stored."
fjdb=no
if [ "$(pg postgres "SELECT 1 FROM pg_database WHERE datname='$FJ_DB'")" = 1 ]; then
  sudo -u postgres pg_dump -p "$PG_PORT" -Fc "$FJ_DB" > "$STAGE/$FJ_DB.dump" || die "missing from this backup: Forgejo (pg_dump failed). Nothing was stored."; fjdb=yes
fi
sudo -u postgres pg_dumpall -p "$PG_PORT" --globals-only > "$STAGE/globals.sql" || die "missing from this backup: database roles (pg_dumpall failed). Nothing was stored."

step=vault
BAO_TOKEN=$(bao write -field=token auth/approle/login role_id=@"$R$BAO_ROOT/backup-role-id" secret_id=@"$R$BAO_ROOT/backup-secret-id") || die "missing from this backup: vault snapshot (the backup login failed). Nothing was stored."; export BAO_TOKEN
bao operator raft snapshot save "$STAGE/vault.snap" || die "missing from this backup: vault snapshot (the snapshot failed). Nothing was stored."
if ! RESTIC_PASSWORD=$(bao kv get -field=restic_password agent_orchestrator/services/backup 2>/dev/null); then
  head -c 32 /dev/urandom | base64 | tr -d '\n' | bao kv put -cas=0 agent_orchestrator/services/backup restic_password=- >/dev/null
  RESTIC_PASSWORD=$(bao kv get -field=restic_password agent_orchestrator/services/backup)
  echo "nightly-backup: made the repository password at agent_orchestrator/services/backup (restic_password). Keep a copy off this box: a restore after its loss needs it."
fi
export RESTIC_PASSWORD
off=$(bao kv get -format=json agent_orchestrator/credentials/backup-offsite 2>/dev/null | jq -c '.data.data') || off=""
unset BAO_TOKEN

step=parts
declare -A state=(); missing=(); paths=("$STAGE" "$KEYS")
have() { state[$1]=stored; }
lack() { state[$1]=missing; missing+=("$(part_words "$1")${2:+ ($2)}"); }
have db; have globals; have vault
install -d -m 0700 "${KEYS%/*}" "$KEYS"
sealid=$(sed -n 's/^[[:space:]]*current_key_id[[:space:]]*=[[:space:]]*"\(.*\)".*/\1/p' "$R$BAO_HCL" 2>/dev/null | head -n 1) || sealid=""
if [ -n "$sealid" ] && systemd-creds decrypt --name=static-key "$R$CRED" "$KEYS/seal.key" >/dev/null && [ -s "$KEYS/seal.key" ]; then printf '%s\n' "$sealid" > "$KEYS/seal.id"; have sealkey; else lack sealkey; fi
if [ -s "$R$BAO_ROOT/admin-role-id" ] && [ -s "$R$BAO_ROOT/admin-secret-id" ]; then cp "$R$BAO_ROOT/admin-role-id" "$R$BAO_ROOT/admin-secret-id" "$KEYS/"; have rootlogins; else lack rootlogins; fi
if [ -e "$R$UPDATE_CRED" ]; then
  if systemd-creds decrypt --name=forgejo-read "$R$UPDATE_CRED" "$KEYS/forgejo-read" >/dev/null && [ -s "$KEYS/forgejo-read" ]; then have updatecred; else lack updatecred; fi
fi
# trees <part> <needed: yes|no> : its folders that are there are stored; one that is not there makes a needed part missing (an empty folder is there)
trees() {
  local p gone="" got=""
  for p in $(part_trees "$1"); do if [ -d "$R$p" ]; then paths+=("$R$p"); got=1; else gone="$gone${gone:+, }$p"; fi; done
  if [ "$2" = yes ] && [ -n "$gone" ]; then lack "$1" "no $gone"; elif [ -n "$got" ]; then have "$1"; fi
}
trees repos yes; trees cardfiles yes; trees skills yes; trees config yes
trees forgejo "$([ "$FORGEJO" = yes ] && echo yes || echo no)"
[ "$FORGEJO" != yes ] || [ $fjdb = yes ] || lack forgejo "no database $FJ_DB"
# the memory service's notes (markdown in git): the agents' memory itself; its index and vectors beside it are rebuilt from them (hms rescan, hms embed)
trees memory "$([ "$MEMORY" = yes ] && echo yes || echo no)"
# the owner's own connectors: every one installed now or ever recorded as installed
conn=$R$LIVE/current/broker/connectors; [ -d "$conn" ] || conn=$R$BRK_HOME/connectors
own_connectors "$conn" "$REL" | record_connectors "$R$OWN_CONNECTORS"
own=$(cat "$R$OWN_CONNECTORS" 2>/dev/null || true)
if [ -n "$own" ]; then
  gone=""; for n in $own; do if [ -x "$conn/$n/connector" ]; then paths+=("$conn/$n"); else gone="$gone${gone:+, }$n"; fi; done
  if [ -n "$gone" ]; then lack connectors "$gone; if removed on purpose, delete the line from $OWN_CONNECTORS"; else have connectors; fi
fi
commit=$(deployed_rev "$R"); version=$(head -n 1 "$REL/RELEASE_VERSION" 2>/dev/null || true); schema=$(apg -X -c 'SELECT coalesce(max(version),0) FROM ao.schema_version') || schema=""
if [[ $commit =~ ^[0-9a-f]{40}$ && $schema =~ ^[0-9]+$ ]]; then have release; else lack release; fi
jq -n --arg commit "$commit" --arg version "$version" --arg schema "$schema" --arg access "$ACCESS" --arg profile "$PROFILE" --arg forgejo "$FORGEJO" --arg memory "$MEMORY" --arg ollama "$OLLAMA" \
  --arg connectors "$own" --arg connectors_dir "${conn#"$R"}" --arg rundir "$KEYS_DIR" \
  --argjson parts "$(for p in $PARTS; do [ -z "${state[$p]:-}" ] || printf '%s %s\n' "$p" "${state[$p]}"; done | jq -Rn '[inputs | split(" ") | {(.[0]): .[1]}] | add')" \
  '{format:1, commit:$commit, version:$version, schema:($schema|tonumber? // 0), access:$access, profile:$profile, forgejo:$forgejo, memory:$memory, ollama:$ollama,
    connectors:($connectors|split("\n")|map(select(. != ""))), connectors_dir:$connectors_dir, keys:$rundir, parts:$parts}' > "$STAGE/manifest.json"
( cd "$STAGE" && sha256sum -- * > SHA256SUMS )

tags=(--tag nightly); [ ${#missing[@]} = 0 ] || tags+=(--tag incomplete)
unread=""
store() { # repository label: back up, forget by the one retention, check
  local repo=$1 rc=0 item
  restic -r "$repo" cat config >/dev/null 2>&1 || restic -r "$repo" init >/dev/null
  restic -r "$repo" backup --quiet --host "$INST_LABEL" "${tags[@]}" --json "${paths[@]}" > "$BASE/backup.$2" 2> "$BASE/backup.$2.err" || rc=$?
  cat "$BASE/backup.$2.err" >&2
  # 3: the snapshot is made, but some files could not be read. In live folders a file that is gone by now was deleted while restic read; one that is still there was not stored.
  if [ $rc = 3 ]; then
    local items; items=$(cat "$BASE/backup.$2" "$BASE/backup.$2.err" | jq -Rr 'fromjson? | select(.message_type=="error") | .item // empty')
    [ -n "$items" ] || unread="restic could not read some files"
    while IFS= read -r item; do [ -z "$item" ] || [ ! -e "$item" ] || unread="could not read $item"; done <<<"$items"
  elif [ $rc != 0 ]; then die "restic backup failed (exit $rc), see journalctl -u paranoia-backup"; fi
  jq -r 'select(.message_type=="summary") | .snapshot_id' "$BASE/backup.$2" > "$BASE/snapshot.$2"
  [ -s "$BASE/snapshot.$2" ] || die "restic made no snapshot"
  # grouped by host alone: restic's default groups by the paths too, and a list that changed would leave the older snapshots for ever
  [ ${#missing[@]} != 0 ] || [ -n "$unread" ] || restic -r "$repo" forget --quiet --host "$INST_LABEL" --tag nightly --group-by host --keep-daily "$DAILY" --keep-weekly "$WEEKLY" --prune
  restic -r "$repo" check --quiet
}
step=local; store "$REPO" local; snap=$(cat "$BASE/snapshot.local")
echo "nightly-backup: local snapshot $snap in $REPO, keeping $DAILY daily and $WEEKLY weekly"

if [ $held = true ]; then
  offsite=held; echo "nightly-backup: this install is restored and not accepted yet: this disk only, nothing written off the box (sudo $REL/ops/restore.sh accept)"
elif [ -n "$off" ] && [ "$off" != null ]; then
  step=offsite
  repo=$(jq -r '.repository // empty' <<<"$off"); [ -n "$repo" ] || die "the credential backup-offsite has no field repository"
  AWS_ACCESS_KEY_ID=$(jq -r '.access_key_id // empty' <<<"$off") AWS_SECRET_ACCESS_KEY=$(jq -r '.secret_access_key // empty' <<<"$off") store "$repo" offsite
  offsite="ok $(cat "$BASE/snapshot.offsite") at ${repo%%\?*}"; echo "nightly-backup: off-box snapshot in ${repo%%\?*}"
else
  echo "nightly-backup: no off-box target (Integrations → Credentials: backup-offsite); this disk only"
fi
unset off RESTIC_PASSWORD
# the missing parts come first: the alert cuts the text
if [ ${#missing[@]} != 0 ]; then
  list=$(printf '%s; ' "${missing[@]}"); step=parts; die "missing from this backup: ${list%; }. The rest was stored; nothing old was removed."
fi
[ -z "$unread" ] || die "$unread. The snapshot was stored without it; nothing old was removed."
step=done; status true ""
