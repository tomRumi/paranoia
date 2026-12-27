#!/usr/bin/env bash
# ops/restore.sh : a whole install back from the nightly backup (ops/nightly-backup.sh), as root on an empty server, from a release: the backup's password and the storage's
# access are all it needs (docs/install.md, section 6).
#   restore.sh [options]     restore; the same command again goes on after a stop
#   restore.sh accept        this server is the install from now on: the nightly backup writes to the storage again
# Options:
#   --credentials <file>        root's, mode 600, lines name=value: repository, password, access_key_id, secret_access_key (without it they are asked for)
#   --snapshot <id>             this snapshot, not the newest
#   --access local|tailscale    not the recorded one (ops/install.sh --access)
#   --tailscale-authkey <file>  joins the server to the tailnet; without it, a server that is not on one is restored with local access
#   --ci-key <file>             the CI user's public key: needed when the backed-up install is a dev box
# Used by itself: restore.sh load <unpacked snapshot> <keys> (ops/install.sh, before the app's first start) and restore.sh images [--list].
# Order: every refusal comes before any change (but restic's own install). The hold ($HELD) is written before the backup's timer exists, the Pause switch is set in the same
# transaction that loads the database, and until `accept` the storage is only read, without a lock.
set -euo pipefail; umask 077
R=$(cd "$(dirname "$0")/.." && pwd)
. "$R/ops/pins.txt"; . "$R/ops/instance.sh"; . "$R/ops/backup-parts.sh"
[ "$(id -u)" = 0 ] || { echo "restore: run as root"; exit 1; }
[ -z "$N" ] || { echo "restore: only the production install is restored"; exit 2; }
DIR=$STATE/restore
WORK=$DIR/work                          # the unpacked snapshot
RUN=/run/paranoia-restore/$INST_LABEL   # its clear keys, in memory
AT="checking"

refuse() { echo "restore: REFUSED: $*. Nothing was restored."; exit 1; }
say() { AT=$*; echo "restore: $*"; }

# app_ao <ao arguments>: the installed program, as the app's account with the app's settings
app_ao() {
  local e; mapfile -t e < <(grep -E '^[A-Z_]+=' "$ETC/app.env")
  # the app's own umask: the proxy, under another user, reads the lists of hosts that the program writes
  (umask 022; cd "$APP_HOME" && sudo -u "$APP_U" -H env "${e[@]}" XDG_RUNTIME_DIR=/run/user/"$(id -u "$APP_U")" "$APP_HOME/bin/ao" "$@")
}

# load <unpacked snapshot> <keys> : the data, into an install whose database, Forgejo and folders are there and whose app has never started
load() {
  local d=$1 keys=$2 m f n src
  ! deployed || { echo "restore: the app has run here: its data stays as it is"; return 0; }
  [ ! -e "$DIR/loaded" ] || { echo "restore: the data is back already"; return 0; }
  m=$d$STAGE_DIR/manifest.json
  echo "restore: loading the database (the agents start paused)"
  # the roles first: the dump's grants name them. Those this server has already say so, which is no fault
  sudo -u postgres psql -p "$PG_PORT" -d postgres -q -f - < "$d$STAGE_DIR/globals.sql" >/dev/null 2>&1 || true
  # one transaction, written whole before it starts: the database is never there without the Pause switch on
  { echo 'DROP SCHEMA IF EXISTS ao CASCADE;'
    pg_restore -f - "$d$STAGE_DIR/$DB.dump"
    echo "INSERT INTO ao.settings(key, value) VALUES ('paused', 'true'::jsonb) ON CONFLICT (key) DO UPDATE SET value = 'true'::jsonb, updated_by = NULL, updated_at = now();"
  } > "$DIR/db.sql"
  sudo -u postgres psql -p "$PG_PORT" -d "$DB" -q -1 -v ON_ERROR_STOP=1 -o /dev/null -f - < "$DIR/db.sql"
  rm -f "$DIR/db.sql"

  if [ "$(jq -r .forgejo "$m")" = yes ]; then
    echo "restore: loading Forgejo"
    systemctl stop forgejo.service
    pgsu "DROP DATABASE IF EXISTS $FJ_DB WITH (FORCE)" >/dev/null
    pgsu "CREATE DATABASE $FJ_DB OWNER git ENCODING 'UTF8' LC_COLLATE 'C.UTF-8' LC_CTYPE 'C.UTF-8' TEMPLATE template0" >/dev/null
    sudo -u postgres pg_restore -p "$PG_PORT" -d "$FJ_DB" --exit-on-error < "$d$STAGE_DIR/$FJ_DB.dump"
    cp -a "$d$FJ_DATA/." "$FJ_DATA/"; chown -R git:git "$FJ_DATA"
    # its secrets, never app.ini: the installer wrote that one for this server's address
    for f in "$d$FJ_ETC"/secrets/*; do
      [ -f "$f" ] || continue; cp "$f" "$FJ_ETC/secrets/${f##*/}"; chown root:git "$FJ_ETC/secrets/${f##*/}"; chmod 0640 "$FJ_ETC/secrets/${f##*/}"
    done
    systemctl start forgejo.service
  fi

  echo "restore: putting the files back"
  for n in git artifacts skills; do
    [ -d "$d$APP_HOME/$n" ] || continue
    tar -C "$d$APP_HOME/$n" -cf - . | as_app tar -C "$APP_HOME/$n" -xpf -
  done
  src=$d$(jq -r .connectors_dir "$m")
  for n in $(jq -r '.connectors[]' "$m"); do
    rm -rf "${BRK_HOME:?}/connectors/$n"; cp -a "$src/$n" "$BRK_HOME/connectors/$n"; chown -R "root:$BRK_U" "$BRK_HOME/connectors/$n"
  done
  jq -r '.connectors[]' "$m" | record_connectors "$OWN_CONNECTORS"
  # the owner's own files and recorded choices in the settings folder; what the installer writes stays the installer's
  (cd "$d$ETC" && find . -type f) | while IFS= read -r f; do
    case $f in ./app.env|./broker.env|./instance.env|./imported|./never-hosts|./bootstrap/*) continue;; esac
    [ -e "$ETC/$f" ] || { install -d -m 0755 "$(dirname "$ETC/$f")"; cp -p "$d$ETC/$f" "$ETC/$f"; }
  done
  if [ -f "$d$ETC/instance.env" ]; then
    while IFS= read -r f; do case $f in AO_*=*) grep -q "^${f%%=*}=" "$MARKER" || echo "$f" >> "$MARKER";; esac; done < "$d$ETC/instance.env"
  fi
  if [ -s "$keys/forgejo-read" ]; then
    install -d -m 0700 "$(dirname "$UPDATE_CRED")"; systemd-creds encrypt --name=forgejo-read "$keys/forgejo-read" "$UPDATE_CRED"
  fi
  : > "$DIR/loaded"
}

case ${1:-} in
  load) load "$2" "$3"; exit 0;;
  images) shift; app_ao image rebuild-missing "$@"; exit $?;;
  accept)
    [ -e "$HELD" ] || { echo "restore: nothing waits for your acceptance here"; exit 0; }
    [ -e "$DIR/done" ] || refuse "the restore has not finished: run the restore command again first"
    rm -f "$HELD"
    systemctl start --no-block paranoia-backup.service || echo "restore: the backup did not start now; it runs tonight"
    echo "restore: accepted. The backup writes to the storage again, from now on."
    exit 0;;
esac

CREDS="" SNAP="" ACCESS_WANT="" TS_KEY="" CI_KEY_FILE=""
while [ $# -gt 0 ]; do
  case $1 in
    --credentials) CREDS=${2:?--credentials <file>}; shift 2;;
    --snapshot) SNAP=${2:?--snapshot <id>}; shift 2;;
    --access) ACCESS_WANT=${2:?--access local|tailscale}; case $ACCESS_WANT in local|tailscale) ;; *) echo "restore: --access is local or tailscale"; exit 2;; esac; shift 2;;
    --tailscale-authkey) TS_KEY=${2:?--tailscale-authkey <file>}; shift 2;;
    --ci-key) CI_KEY_FILE=${2:?--ci-key <file>}; shift 2;;
    *) echo "usage: restore.sh [--credentials <file>] [--snapshot <id>] [--access local|tailscale] [--tailscale-authkey <file>] [--ci-key <file>] | restore.sh accept"; exit 2;;
  esac
done

# ---------- may a restore run here ----------
[ ! -e "$DIR/done" ] || refuse "this server is restored already (to accept it: sudo $R/ops/restore.sh accept)"
if [ ! -e "$DIR/snapshot" ]; then
  ! { deployed || [ -e "$ETC/app.env" ] || [ -e "$MARKER" ] || [ -e "$BAO_ROOT/admin-role-id" ]; } || refuse "there is an install on this server already; a restore needs an empty one"
fi
[ -z "$TS_KEY" ] || [ -f "$TS_KEY" ] || refuse "the file $TS_KEY is not there"
[ -z "$CI_KEY_FILE" ] || [ -f "$CI_KEY_FILE" ] || refuse "the file $CI_KEY_FILE is not there"
install -d -m 0755 "$STATE" "${HELD%/*}"; install -d -m 0700 "$DIR"
exec 9>"$DIR/lock"; flock -n 9 || { echo "restore: another restore runs"; exit 1; }
# once the installer has had a snapshot, this server holds parts of it (the vault, the data): another one is never mixed in
if [ -e "$DIR/installing" ] && [ -n "$SNAP" ] && [ "$SNAP" != "$(cat "$DIR/snapshot")" ]; then
  echo "restore: REFUSED: this server already holds parts of snapshot $(cat "$DIR/snapshot"). Run the command without --snapshot to go on with it, or restore $SNAP on another empty server."
  exit 1
fi

# ---------- the storage: its access by environment only, never on a command line ----------
cred() { sed -n "s/^$1=//p" "$CREDS" | head -n 1; }
if [ -n "$CREDS" ]; then
  [ -f "$CREDS" ] && [ -O "$CREDS" ] && (( (8#$(stat -c %a "$CREDS") & 8#077) == 0 )) || refuse "$CREDS must be a file of root's that no one else can read (chmod 600)"
  RESTIC_REPOSITORY=$(cred repository); RESTIC_PASSWORD=$(cred password); AWS_ACCESS_KEY_ID=$(cred access_key_id); AWS_SECRET_ACCESS_KEY=$(cred secret_access_key)
else
  IFS= read -r -p "Backup repository: " RESTIC_REPOSITORY
  IFS= read -r -s -p "Backup password: " RESTIC_PASSWORD; echo
  IFS= read -r -p "Storage access key id (empty for a folder): " AWS_ACCESS_KEY_ID
  IFS= read -r -s -p "Storage secret access key (empty for a folder): " AWS_SECRET_ACCESS_KEY; echo
fi
[ -n "$RESTIC_REPOSITORY" ] && [ -n "$RESTIC_PASSWORD" ] || refuse "the repository and the password are both needed"
export RESTIC_REPOSITORY RESTIC_PASSWORD AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY

clear_copies() { rm -rf "$WORK" "$RUN"; rm -f "$DIR/db.sql"; }
ended() {
  local rc=$?; clear_copies
  [ $rc = 0 ] || [ ! -e "$DIR/snapshot" ] || echo "restore: stopped while $AT. The same command again goes on from here."
}
trap ended EXIT; trap 'exit 143' TERM; trap 'exit 130' INT; trap 'exit 129' HUP
clear_copies   # what a run that was killed outright left

command -v restic >/dev/null 2>&1 && command -v jq >/dev/null 2>&1 || { say "installing restic and jq"; apt-get update </dev/null >/dev/null && apt-get install -y restic jq </dev/null >/dev/null; }

# ---------- which snapshot: a whole one, that this release can read ----------
say "reading the storage"
list=$(restic snapshots --no-lock --json --host "$INST_LABEL" --tag nightly) || refuse "the storage could not be read (repository, password or access)"
[ -n "$SNAP" ] || SNAP=$(cat "$DIR/snapshot" 2>/dev/null || true)
[ -n "$SNAP" ] && [ "$SNAP" != latest ] || SNAP=$(jq -r 'sort_by(.time) | last | .short_id // empty' <<<"$list")   # recorded by its id: "latest" would move
[ -n "$SNAP" ] || refuse "the repository holds no nightly backup"
whole=$(jq -r '[.[] | select((.tags // []) | index("incomplete") | not)] | sort_by(.time) | last | if . then "\(.short_id) of \(.time[:16])" else empty end' <<<"$list")
other="${whole:+. The newest whole one is $whole: add --snapshot ${whole%% *}}"
m=$(restic dump --no-lock "$SNAP" "$STAGE_DIR/manifest.json") || refuse "snapshot $SNAP has no manifest: it is from before this release could restore$other"
[ "$(jq -r '.format // empty' <<<"$m")" = 1 ] || refuse "snapshot $SNAP has a manifest this release does not know: take a newer release$other"
lacking=$(jq -r '. as $m | (["db","globals","vault","sealkey","rootlogins","repos","cardfiles","skills","config","release"]
    + (if .forgejo == "yes" then ["forgejo"] else [] end) + (if .memory == "yes" then ["memory"] else [] end) + (if (.connectors | length) > 0 then ["connectors"] else [] end)
    + [.parts | to_entries[] | select(.value != "stored") | .key]) | unique | .[] | select($m.parts[.] != "stored")' <<<"$m")
if [ -n "$lacking" ]; then
  words=""; for p in $lacking; do words="$words${words:+, }$(part_words "$p")"; done
  refuse "snapshot $SNAP is not whole, it lacks: $words$other"
fi
mv_=$(jq -r .version <<<"$m") ms=$(jq -r .schema <<<"$m")
rv=$(head -n 1 "$R/RELEASE_VERSION" 2>/dev/null || true)
rs=0; for f in "$R"/migrations/[0-9]*.sql; do [ -e "$f" ] || continue; f=${f##*/}; f=$((10#${f%%_*})); [ "$f" -le "$rs" ] || rs=$f; done
if [ "$rs" -lt "$ms" ] || { [ -n "$rv" ] && [ -n "$mv_" ] && [ "$(printf '%s\n%s\n' "$mv_" "$rv" | sort -V | head -n 1)" != "$mv_" ]; }; then
  refuse "this release (${rv:-no version}, schema $rs) is older than the one that ran (${mv_:-no version}, schema $ms): take release ${mv_:-of that schema} or newer"
fi

# ---------- the installer's choices ----------
profile=$(jq -r .profile <<<"$m") forgejo=$(jq -r .forgejo <<<"$m") memory=$(jq -r .memory <<<"$m") ollama=$(jq -r .ollama <<<"$m") had=$(jq -r .access <<<"$m")
args=(--profile "$profile")
if [ "$profile" = devbox ]; then
  [ -n "$CI_KEY_FILE" ] || refuse "the backed-up install is a dev box: give the public key of its CI user with --ci-key <file>"
fi
case $forgejo in yes|no) args+=(--forgejo "$forgejo");; esac
case $memory in yes|no) args+=(--memory "$memory");; esac
case $ollama in yes|no) args+=(--ollama "$ollama");; esac
access=${ACCESS_WANT:-$had}
if [ "$access" = tailscale ] && [ -z "$TS_KEY" ] && ! grep -q . < <(tailscale ip -4 2>/dev/null); then
  [ -z "$ACCESS_WANT" ] || refuse "this server is on no tailnet: give --tailscale-authkey <file>, or --access local"
  access=local
  echo "restore: the old install was reached over the tailnet, and this server is on none: it is restored with local access"
fi
args+=(--access "$access")
[ -z "$TS_KEY" ] || args+=(--box --tailscale-authkey "$TS_KEY")

# ---------- unpack, hold, install ----------
echo "$SNAP" > "$DIR/snapshot"
echo "restored from snapshot $SNAP at $(date -u +%FT%TZ); ops/restore.sh accept removes this" > "$HELD"; chmod 0644 "$HELD"
say "unpacking snapshot $SNAP"
kd=$(jq -r .keys <<<"$m")
install -d -m 0700 "$WORK" "${RUN%/*}" "$RUN"
restic restore --no-lock "$SNAP" --target "$WORK" --exclude "$kd" >/dev/null
restic restore --no-lock "$SNAP" --target "$RUN" --include "$kd" >/dev/null
unset RESTIC_REPOSITORY RESTIC_PASSWORD AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY
( cd "$WORK$STAGE_DIR" && sha256sum --quiet -c SHA256SUMS )
[ ! -s "$WORK$ETC/never-hosts" ] || args+=(--never-hosts "$WORK$ETC/never-hosts")
[ "$memory" != yes ] || args+=(--wiki "$WORK$HMS_DIR/memory")
[ "$profile" != devbox ] || args+=("$(cat "$CI_KEY_FILE")")
say "installing"
: > "$DIR/installing"
(umask 022; exec bash "$R/ops/install.sh" --restore-data "$WORK" "$RUN$kd" "${args[@]}")
clear_copies
: > "$DIR/done"
say "finishing"
systemctl start --no-block paranoia-backup.service || true   # held: this disk only; its status says how to accept

# ---------- what came back, what did not, what is left ----------
images=$(app_ao image rebuild-missing --list 2>/dev/null) || images="unknown"
if grep -q '^build ' <<<"$images"; then
  systemd-run --collect --unit=paranoia-rebuild-images /usr/bin/env bash "$R/ops/restore.sh" images >/dev/null || echo "restore: the image builds did not start: sudo $R/ops/restore.sh images"
fi
echo
echo "CAME BACK (snapshot $SNAP):"
for p in $(jq -r '.parts | to_entries[] | select(.value == "stored") | .key' <<<"$m"); do echo "  - $(part_words "$p")"; done
echo "DID NOT COME BACK:"
echo "  - run folders and unfinished workspaces (they are not in the backup)"
sed -n 's/^norecipe /  - the image of /p' <<<"$images"
[ "$images" != unknown ] || echo "  - which project images are missing could not be read: sudo $R/ops/restore.sh images --list"
! grep -q '^build ' <<<"$images" || echo "  - $(grep -c '^build ' <<<"$images") project images are being built again now (journalctl -u paranoia-rebuild-images)"
echo "LEFT TO DO BY HAND:"
echo "  - look around, then turn Pause off (Settings > Limits). Turn it off on one server only: two that use the same model logins sign each other out"
echo "  - accept this server, so the backup writes to the storage again: sudo $R/ops/restore.sh accept"
for k in ntfy_url forgejo_url; do
  v=$(apg -X -c "SELECT value #>> '{}' FROM ao.settings WHERE key = '$k'" 2>/dev/null) || v=""
  [ -z "$v" ] || echo "  - check the stored address $k (Settings): $v"
done
[ "$had" != tailscale ] || echo "  - the server's name and address on the tailnet are not in the backup$([ "$access" = local ] && echo ": to reach it over the tailnet, run ops/install.sh --access tailscale --tailscale-authkey <file>")"
echo "  - the notification server is new: make the logins of your phone again"
