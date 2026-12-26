#!/usr/bin/env bash
# ops/nightly-backup.sh : the nightly backup, as root on the box (paranoia-backup.timer): what a rebuilt box needs back, in one restic repository on this disk and, when the owner has
# declared an off-box target, in a second one off the box, both with one retention. It is not ops/backup.sh, the rollback point a deploy takes of the ao schema and the binaries.
# What: the app's and Forgejo's databases (pg_dump -Fc) and the roles (pg_dumpall --globals-only), the vault (a raft snapshot through AppRole backup), Forgejo's data and config
# (/srv/forgejo, /etc/forgejo) and the install's config ($ETC). The dumps are staged in $STAGE (root-only, replaced each night); restic stores the stage and the trees.
# Retention: the instance settings backup_keep_daily and backup_keep_weekly (ao.settings; 14 and 8 when not set), applied to both repositories by restic forget --prune.
# Secrets, all in the vault, read through AppRole backup (ops/openbao/backup.hcl): the repositories' password, agent_orchestrator/services/backup field restic_password, made by the
# first run (create-only: never replaced); the owner keeps a copy off the box, as a restore after the loss of the box needs it. The off-box target is the credential backup-offsite
# (Integrations → Credentials; fields repository, access_key_id, secret_access_key). None declared: this disk only, and the status says so.
# The outcome is $STATUS (JSON: at, ok, step, error, snapshot, offsite; mode 644, no secret in it), which the app's backup alert reads. A failed step stops the run before any forget.
# Only ci/harness-proof/P0j-nightly-backup.sh sets AO_NIGHTLY_TEST_ROOT (a directory standing in for /, every path below it; the tools are stand-ins on its PATH).
set -euo pipefail; umask 077
R=${AO_NIGHTLY_TEST_ROOT:-}
. "$(dirname "$0")/pins.txt"; . "$(dirname "$0")/instance.sh"
BASE=$R/var/backups/paranoia/$INST_LABEL STAGE=$R/var/backups/paranoia/$INST_LABEL/stage REPO=$R/var/backups/paranoia/$INST_LABEL/restic
STATUS=$R/var/lib/paranoia/backup/$INST_LABEL.json
FJ_DATA=$R/srv/forgejo FJ_ETC=$R/etc/forgejo FJ_DB=forgejo
export BAO_ADDR=http://127.0.0.1:$BAO_PORT
step=start offsite=none snap=""

status() { # ok error
  install -d -m 0755 "${STATUS%/*}"
  jq -n --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --argjson ok "$1" --arg step "$step" --arg error "$2" --arg snapshot "$snap" --arg offsite "$offsite" \
    '{at:$at, ok:$ok, step:$step, error:$error, snapshot:$snapshot, offsite:$offsite}' > "$STATUS.new"
  chmod 0644 "$STATUS.new"; mv -f "$STATUS.new" "$STATUS"; : > "$BASE/stated"
}
die() { echo "nightly-backup: $step: $1"; status false "$1"; exit 1; }
install -d -m 0700 "$BASE"; rm -f "$BASE/stated"
# a step that fails without its own words (set -e) is stated here; die (also inside a $(...)) has stated it already
trap 'rc=$?; [ $rc = 0 ] || [ -f "$BASE/stated" ] || { echo "nightly-backup: $step failed (exit $rc)"; status false "the step failed (exit $rc), see journalctl -u paranoia-backup"; }' EXIT
exec 9>"$BASE/lock"; flock -n 9 || { echo "nightly-backup: another run holds $BASE/lock"; exit 1; }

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
sudo -u postgres pg_dump -p "$PG_PORT" -Fc "$DB" > "$STAGE/$DB.dump"
if [ "$(pg postgres "SELECT 1 FROM pg_database WHERE datname='$FJ_DB'")" = 1 ]; then sudo -u postgres pg_dump -p "$PG_PORT" -Fc "$FJ_DB" > "$STAGE/$FJ_DB.dump"; fi
sudo -u postgres pg_dumpall -p "$PG_PORT" --globals-only > "$STAGE/globals.sql"

step=vault
BAO_TOKEN=$(bao write -field=token auth/approle/login role_id=@"$R$BAO_ROOT/backup-role-id" secret_id=@"$R$BAO_ROOT/backup-secret-id"); export BAO_TOKEN
bao operator raft snapshot save "$STAGE/vault.snap"
if ! RESTIC_PASSWORD=$(bao kv get -field=restic_password agent_orchestrator/services/backup 2>/dev/null); then
  head -c 32 /dev/urandom | base64 | tr -d '\n' | bao kv put -cas=0 agent_orchestrator/services/backup restic_password=- >/dev/null
  RESTIC_PASSWORD=$(bao kv get -field=restic_password agent_orchestrator/services/backup)
  echo "nightly-backup: made the repository password at agent_orchestrator/services/backup (restic_password). Keep a copy off this box: a restore after its loss needs it."
fi
export RESTIC_PASSWORD
off=$(bao kv get -format=json agent_orchestrator/credentials/backup-offsite 2>/dev/null | jq -c '.data.data') || off=""
unset BAO_TOKEN
( cd "$STAGE" && sha256sum -- * > SHA256SUMS )

# the memory service's notes (markdown in git, $HMS_DIR/memory): the agents' memory itself; its index and vectors beside it are rebuilt from them (hms rescan, hms embed)
paths=("$STAGE"); for p in "$FJ_DATA" "$FJ_ETC" "$R$ETC" "$R$HMS_DIR/memory"; do [ -e "$p" ] && paths+=("$p"); done
store() { # repository label: back up, forget by the one retention, check
  local repo=$1
  restic -r "$repo" cat config >/dev/null 2>&1 || restic -r "$repo" init >/dev/null
  restic -r "$repo" backup --quiet --host "$INST_LABEL" --tag nightly --json "${paths[@]}" | jq -r 'select(.message_type=="summary") | .snapshot_id' > "$BASE/snapshot.$2"
  restic -r "$repo" forget --quiet --host "$INST_LABEL" --tag nightly --keep-daily "$DAILY" --keep-weekly "$WEEKLY" --prune
  restic -r "$repo" check --quiet
}
step=local; store "$REPO" local; snap=$(cat "$BASE/snapshot.local")
echo "nightly-backup: local snapshot $snap in $REPO, keeping $DAILY daily and $WEEKLY weekly"

if [ -n "$off" ] && [ "$off" != null ]; then
  step=offsite
  repo=$(jq -r '.repository // empty' <<<"$off"); [ -n "$repo" ] || die "the credential backup-offsite has no field repository"
  AWS_ACCESS_KEY_ID=$(jq -r '.access_key_id // empty' <<<"$off") AWS_SECRET_ACCESS_KEY=$(jq -r '.secret_access_key // empty' <<<"$off") store "$repo" offsite
  offsite="ok $(cat "$BASE/snapshot.offsite") at ${repo%%\?*}"; echo "nightly-backup: off-box snapshot in ${repo%%\?*}"
else
  echo "nightly-backup: no off-box target (Integrations → Credentials: backup-offsite); this disk only"
fi
unset off RESTIC_PASSWORD
step=done; status true ""
