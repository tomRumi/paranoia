# ops/instance.sh : the names of one AO install, in one place (LLD 3.1, R13, R45), and the helpers the root scripts of a release share. Sourced by ops/install.sh, ops/box.sh,
# ops/deploy.sh, ops/backup.sh, ops/memory/install.sh, ops/openbao/*.sh, ops/config-export-role.sh. AO_INST empty = production, the install named app, with the names it has always had.
# AO_INST=<name> = a second install on the same box, every per-instance name with the suffix: its own users, Postgres cluster, /etc/ao_<name>, /srv/ao_<name>, units, OpenBao, hms,
# squid and ntfy. Box-level parts are ops/box.sh's, not named here. The rest that tells them apart is a value of this table, which the scripts test (never the mode): MAIN_ONLY,
# CI_USER (the box's CI user is this install's), WATCHDOG, SERVE_PORT (none: no tailscale serve entries), USER_SHELL, SUBUID_APP/BRK (none: useradd picks the ranges).
# The ports of an instance are a block of 8 from its base port (AO_PORT in its marker file): app, deputy tools, OpenBao, OpenBao cluster, hms, ntfy, Postgres, the broker's webhook
# listener (AO_WEBHOOK_ADDR, loopback beside Forgejo). PORT_OFFSETS is that block, the one list ops/install.sh checks a new block against.
PORT_OFFSETS="0 1 2 3 4 5 6 7"
N=${AO_INST:-}
case $N in
  "") ;;
  app|broker|hms|ci|pg|owner|ntfy|bao) echo "instance: '$N' would name a production path (/etc/ao_$N or /srv/ao_$N); pick another name"; exit 1;;
  *[!a-z0-9]*|[!a-z]*) echo "instance: '$N' is not a name: lower-case letters and digits, starting with a letter"; exit 1;;
esac
if [ -z "$N" ]; then
  APP_U=ao_app BRK_U=ao_broker HMS_U=ao_hms NTFY_U=ao_ntfy
  ETC=/etc/ao_app APP_HOME=/srv/ao_app BRK_HOME=/srv/ao_broker HMS_DIR=/srv/ao_hms NTFY_DIR=/srv/ao_ntfy ROOTBIN=/usr/local/bin
  DB=agent_orchestrator PG_PORT=5432 PG_CLUSTER=main DSN_USER=
  U_APP=ao U_BRK=ao-broker U_HMS=ao-hms U_NTFY=ao-ntfy U_BAO=openbao
  APP_PORT=8310 DEPUTY_PORT=8311 NTFY_PORT=8312 WEBHOOK_PORT=8313 HMS_PORT=8766 BAO_PORT=8200 BAO_CPORT=8201 NTFY_TS_PORT=8444
  BAO_DATA=/opt/openbao/data BAO_LOG=/var/log/openbao BAO_HCL=/etc/openbao/openbao.hcl BAO_ROOT=/root/openbao CRED=/etc/credstore.encrypted/openbao-static-key.cred
  BACKUP_DIR=/root/fn-backup INST_LABEL=ao SQUID_PREFIX=ao NET_BASE=10.90 EXP_U=ao_export
  MAIN_ONLY=yes CI_USER=ao_ci WATCHDOG=yes SERVE_PORT=8443 USER_SHELL=/bin/bash SUBUID_APP=710000 SUBUID_BRK=780000
else
  APP_U=ao_app_$N BRK_U=ao_broker_$N HMS_U=ao_hms_$N NTFY_U=ao_ntfy_$N
  ETC=/etc/ao_$N APP_HOME=/srv/ao_$N/app BRK_HOME=/srv/ao_$N/broker HMS_DIR=/srv/ao_$N/hms NTFY_DIR=/srv/ao_$N/ntfy ROOTBIN=/srv/ao_$N/bin
  DB=ao_ti_$N PG_CLUSTER=ao_$N DSN_USER=ao_app
  U_APP=ao-$N U_BRK=ao-broker-$N U_HMS=ao-hms-$N U_NTFY=ao-ntfy-$N U_BAO=ao-bao-$N
  BAO_DATA=/srv/ao_$N/openbao/data BAO_LOG=/srv/ao_$N/openbao/log BAO_HCL=/etc/ao_$N/openbao.hcl BAO_ROOT=/root/ao_$N/openbao CRED=/etc/credstore.encrypted/ao_$N-openbao-static-key.cred
  BACKUP_DIR=/root/ao_$N/backup INST_LABEL=ao-$N SQUID_PREFIX=ao-$N EXP_U=ao_export_$N
  MAIN_ONLY="" CI_USER="" WATCHDOG="" SERVE_PORT="" USER_SHELL=/usr/sbin/nologin SUBUID_APP="" SUBUID_BRK=""
fi
# root's own records (what is deployed, the update status the page reads) and the system units; names, so a test can stand a tree in for them
STATE=/var/lib/paranoia UNITDIR=/etc/systemd/system
# the running version (ops/versions.sh): everything in use is one root-owned directory under $VERS, named by the one link $CUR; $MARK exists while an update switches it.
# $RELEASES: the received releases, by commit
LIVE=/usr/local/lib/paranoia-live/${N:-app} RELEASES=/usr/local/lib/paranoia
# $ETC/instance.env, written by ops/install.sh. Of an instance it is the marker: AO_INSTANCE_OF, AO_PORT, AO_NET_BASE (no marker, no uninstall). Of both modes: AO_ACCESS.
MARKER=$ETC/instance.env
if [ -n "$N" ] && [ -f "$MARKER" ]; then AO_PORT=$(sed -n 's/^AO_PORT=//p' "$MARKER"); NET_BASE=$(sed -n 's/^AO_NET_BASE=//p' "$MARKER"); fi
if [ -n "$N" ] && [ -n "${AO_PORT:-}" ]; then
  APP_PORT=$AO_PORT DEPUTY_PORT=$((AO_PORT+1)) BAO_PORT=$((AO_PORT+2)) BAO_CPORT=$((AO_PORT+3)) HMS_PORT=$((AO_PORT+4)) NTFY_PORT=$((AO_PORT+5)) PG_PORT=$((AO_PORT+6)) WEBHOOK_PORT=$((AO_PORT+7))
  NTFY_TS_PORT=$NTFY_PORT   # on the tailnet address, so it does not meet ntfy's loopback listener; production's 8444 is not an instance's
fi
# the access choice (R40), AO_ACCESS in $MARKER, recorded by ops/install.sh --access: local = AO, Forgejo and ntfy listen on loopback only (reached by an SSH tunnel); tailscale = AO
# listens on the box's tailnet address too (an instance; production only through its serve entry, env_files) and AO, Forgejo and ntfy (https port NTFY_TS_PORT, R41 b) get `tailscale serve` entries. Read here only: the listen address, Forgejo and the serve entries follow ACCESS.
# access_of [root] : that choice; a test root in front (the box check's test)
# not recorded: a production install from before the choice (it has an app.env) counts as tailscale, as production was always on the tailnet then; anything else is local
access_of() {
  local a; a=$(sed -n 's/^AO_ACCESS=//p' "${1:-}$MARKER" 2>/dev/null || true)
  [ -n "$a" ] || { [ -z "$N" ] && [ -f "${1:-}$ETC/app.env" ] && a=tailscale || a=local; }
  echo "$a"
}
ACCESS=$(access_of)
# the repositories of a box that deploys its own main (ops/autodeploy.sh and its units, ops/forgejo/repo.sh): AO_SRC_REPO and AO_HMS_SRC_REPO (owner/name) in $MARKER, written once by root on
# such a box; without them, the names ops/forgejo/repo.sh creates by default
SRC_REPO=$(sed -n 's/^AO_SRC_REPO=//p' "$MARKER" 2>/dev/null || true); SRC_REPO=${SRC_REPO:-paranoia/paranoia}
HMS_SRC_REPO=$(sed -n 's/^AO_HMS_SRC_REPO=//p' "$MARKER" 2>/dev/null || true); HMS_SRC_REPO=${HMS_SRC_REPO:-paranoia/harness-memory-service}
# the profile (v3 M2), AO_PROFILE in $MARKER, recorded by ops/install.sh --profile: product = the product alone (no CI user, no CI timer, no Forgejo runner, no Go; the release
# brings prebuilt binaries); devbox = the product plus the layer of the box that builds Paranoia itself (the CI user ao_ci, its nightly timer, the Forgejo runner, root's Go).
# AO_OLLAMA and AO_FORGEJO (yes|no) record the two optional box parts the same way. Only production has a profile: an instance is a second install on a box whose profile it is.
# Not recorded (profile_rule): a box with the CI user, or a production install from before the profile (it has an app.env), is devbox; anything else is product.
profile_rule() { if [ -n "$N" ]; then echo ""; elif id ao_ci >/dev/null 2>&1 || [ -f $ETC/app.env ]; then echo devbox; else echo product; fi; }
PROFILE=$(sed -n 's/^AO_PROFILE=//p' "$MARKER" 2>/dev/null || true); [ -n "$PROFILE" ] || PROFILE=$(profile_rule)
# part_choice <recorded> <given> <present: yes|no> <profile default> : what an optional part is. Given wins; else the recorded choice; else a part that is there counts as chosen
# (an install never removes one); else the profile's default.
part_choice() { if [ -n "$2" ]; then echo "$2"; elif [ -n "$1" ]; then echo "$1"; elif [ "$3" = yes ]; then echo yes; else echo "$4"; fi; }
[ "$PROFILE" = devbox ] || CI_USER=""   # the CI user and its timer are the dev-box layer's
rec_of() { sed -n "s/^$1=//p" "$MARKER" 2>/dev/null || true; }
OLLAMA=$(part_choice "$(rec_of AO_OLLAMA)" "" "$(command -v ollama >/dev/null 2>&1 && echo yes || echo no)" "$([ "$PROFILE" = devbox ] && echo yes || echo no)")
FORGEJO=$(part_choice "$(rec_of AO_FORGEJO)" "" "$([ -x /usr/local/bin/forgejo ] && echo yes || echo no)" yes)
# the memory service, harness-memory (hms): a product of its own that Paranoia works without (owner, 2026-12-17). AO_MEMORY in $MARKER, recorded by ops/install.sh --memory or
# by ops/memory/attach.sh (the Memory page's Connect, through the update request); default no. Only then are hms installed, its address in the env files and the seed run.
# An instance (a test install) keeps its own hms as before.
if [ -n "$N" ]; then MEMORY=yes; else MEMORY=$(part_choice "$(rec_of AO_MEMORY)" "" "$([ -x /usr/local/bin/hms ] && echo yes || echo no)" no); fi
# PARANOIA_MEMORY: a choice an update tries (ops/memory/attach.sh, ops/install.sh); ops/deploy.sh records it in $MARKER once the version it switched to is healthy
[ -z "${PARANOIA_MEMORY:-}" ] || MEMORY=$PARANOIA_MEMORY
# AO_TEST_MODULES=yes (ops/install.sh --test-modules, a test install such as the CI acceptance VM): the deploy installs the product's test modules with the connectors
# (ops/install-connectors.sh --with-test-modules: seed/connectors' fake and fake-provider). Not recorded: no. Production never records it.
TEST_MODULES=$(rec_of AO_TEST_MODULES); [ "$TEST_MODULES" = yes ] || TEST_MODULES=no
BAO_ADDR=http://127.0.0.1:${BAO_PORT:-}
DSN="host=/var/run/postgresql port=${PG_PORT:-} dbname=$DB${DSN_USER:+ user=$DSN_USER}"
[ -n "$N" ] || DSN="host=/var/run/postgresql dbname=$DB"   # production: as it always was (the unit's user is the role)
PG_UNIT=postgresql.service; [ -z "$N" ] || PG_UNIT=postgresql@${POSTGRES_MAJOR:?pins first}-$PG_CLUSTER.service
# render <template> : a unit or config of ops/ with the names above put in (for production the result is byte for byte what it was before the names were variables)
render() {
  sed -e "s#@CUR@#$LIVE/current#g; s#@LIVE@#$LIVE#g; s#@SETTLE@#paranoia-settle${N:+-$N}#g; s#@U_APP@#$U_APP#g; s#@U_BRK@#$U_BRK#g" -e "s#@APP_U@#$APP_U#g; s#@BRK_U@#$BRK_U#g; s#@HMS_U@#$HMS_U#g; s#@NTFY_U@#$NTFY_U#g; s#@ETC@#$ETC#g; s#@APP_HOME@#$APP_HOME#g; s#@BRK_HOME@#$BRK_HOME#g" \
      -e "s#@U_HMS@#$U_HMS#g; s#@HMS_DIR@#$HMS_DIR#g; s#@NTFY_DIR@#$NTFY_DIR#g; s#@ROOTBIN@#$ROOTBIN#g; s#@PG_UNIT@#$PG_UNIT#g; s#@HMS_PORT@#$HMS_PORT#g; s#@NTFY_PORT@#$NTFY_PORT#g" \
      -e "s#@BAO_PORT@#$BAO_PORT#g; s#@BAO_CPORT@#$BAO_CPORT#g; s#@BAO_HCL@#$BAO_HCL#g; s#@BAO_DATA@#$BAO_DATA#g; s#@BAO_LOG@#$BAO_LOG#g; s#@CRED@#$CRED#g; s#@U_BAO@#$U_BAO#g" \
      -e "s#@SEAL_KEY_ID@#${SEAL_KEY_ID:-}#g; s#@NTFY_BASE@#${NTFY_BASE:-http://127.0.0.1:$NTFY_PORT}#g; s#@SRC_REPO@#$SRC_REPO#g; s#@HMS_SRC_REPO@#$HMS_SRC_REPO#g" \
      -e "s#@AO_UID@#$(id -u "$APP_U" 2>/dev/null)#g" "$1"
}
# put_new <file> <mode> [<owner:group>] : <file>.new (the caller's) replaces <file> when it differs, else is removed. Status 0 replaced, 1 the same (`if put_new`); a failure exits.
put_new() {
  if cmp -s "$1.new" "$1"; then rm -f "$1.new"; return 1; fi
  { chmod "$2" "$1.new" && { [ -z "${3:-}" ] || chown "$3" "$1.new"; } && mv -f "$1.new" "$1"; } || { echo "put: $1 could not be replaced" >&2; exit 1; }
}
# put_unit <template> <unit> : the template rendered (above) to /etc/systemd/system/<unit>, put_new's status. The caller runs daemon-reload when it was replaced.
put_unit() { render "$1" > "$UNITDIR/$2.new" || exit 1; put_new "$UNITDIR/$2" 0644; }
# fetch <url> <sha256> : a checked download in a new temp dir (its path printed), under the URL's own name (apt takes a package file only by its .deb name)
fetch() {
  local t f; t=$(mktemp -d); f=$t/${1##*/}; curl -4 -fsSL "$1" -o "$f" || { echo "install: download of $1 failed" >&2; return 1; }
  echo "$2  $f" | sha256sum -c - >/dev/null || { echo "install: $1 is not the file of ops/pins.txt (sha256); nothing installed" >&2; rm -rf "$t"; return 1; }
  echo "$f"
}
pgsu() { sudo -u postgres psql -p "$PG_PORT" -v ON_ERROR_STOP=1 -tAc "$1" "${@:2}"; }
# apg <psql args>: psql as the app's own account, for what that account can write (the ao schema): a view or a trigger it made then runs as itself, never as the superuser
apg() { sudo -u $APP_U psql -p $PG_PORT -d $DB ${DSN_USER:+-U $DSN_USER} -q -tA -v ON_ERROR_STOP=1 "$@"; }
# a token of the AppRole "admin" of this install's OpenBao (root's own login, files under $BAO_ROOT; the secret travels through files and a pipe, never an argv)
bao_admin() { jq -Rn --rawfile r "$BAO_ROOT/admin-role-id" --rawfile s "$BAO_ROOT/admin-secret-id" '{role_id:($r|rtrimstr("\n")),secret_id:($s|rtrimstr("\n"))}' | BAO_ADDR=$BAO_ADDR bao write -field=token auth/approle/login -; }
# runs a command as a service user with its user manager's runtime directory (rootless podman, user units)
asu() { local u=$1; shift; sudo -u "$u" -H env XDG_RUNTIME_DIR=/run/user/$(id -u "$u") bash -c "cd ~ && $*"; }
# ntfy_base : ntfy's one address (R41 b), for the broker that publishes and the phone that subscribes: with tailscale the box's tailnet name on ntfy's own https port (the serve
# entry of ops/install.sh; the box reaches its own name too), else loopback. ntfy's base-url (its unit, ops/install-ntfy.sh) and the ntfy_url ops/install.sh writes once into AO's settings.
ntfy_base() { local h; [ "$ACCESS" != local ] || { echo "http://127.0.0.1:$NTFY_PORT"; return; }
  h=$(tailscale status --json | jq -r '.Self.DNSName // empty' | sed 's/\.$//'); [ -n "$h" ] || { echo "instance: no tailnet name (tailscale status): ntfy has no address" >&2; return 1; }; echo "https://$h:$NTFY_TS_PORT"; }
# deployed [root] : this install has had a healthy deploy. The one answer is root's own record (ops/versions.sh record_deployed), never $APP_HOME/REVISION: the app's account can
# delete or rewrite that copy, and an update then skipped its backup and had no way back. root: a test root in front (backup's test).
deployed() { [ -s "${1:-}$STATE/deployed.$APP_U" ]; }
deployed_rev() { head -c 40 "${1:-}$STATE/deployed.$APP_U" 2>/dev/null || true; }
# on_layout [root] : the app's unit runs the whole version $LIVE/current names (ops/versions.sh)
on_layout() { grep -qs "^ExecStart=$LIVE/current/" "${1:-}$UNITDIR/$U_APP.service"; }
# record_or_refuse <who> [root] : no record, but the app's tree has a REVISION: an install from before the record, or one that lost it. It is neither taken for a first deploy (no
# backup, no way back) nor is anything the app's copy says believed: the caller stops before any change, and root writes the record once, by the command said here.
record_or_refuse() {
  local root=${2:-} c=""
  ! deployed "$root" && { [ -e "$root$APP_HOME/REVISION" ] || [ -L "$root$APP_HOME/REVISION" ]; } || return 0   # root-ok: only that it is there stops the update; nothing in it is read
  ! { on_layout "$root" && [ -f "$root$LIVE/current/.complete" ]; } || c=$(head -c 40 "$root$LIVE/current/REVISION" 2>/dev/null || true)
  [[ $c =~ ^[0-9a-f]{40}$ ]] || c=$(curl -s -m 2 "http://127.0.0.1:${APP_PORT:-0}/healthz" | jq -r '.revision // empty' 2>/dev/null || true)
  [[ $c =~ ^[0-9a-f]{40}$ ]] || c="<the 40-character commit that runs>"
  RECORD_REFUSAL="root has no record of what runs ($root$STATE/deployed.$APP_U), but $root$APP_HOME/REVISION is there. If this install runs, record it once, as root: echo '$c' | sudo install -D -m 0644 /dev/stdin $STATE/deployed.$APP_U   and run the update again. If it never passed a health check, remove $APP_HOME/REVISION instead"
  echo "$1: REFUSED: $RECORD_REFUSAL. Nothing was changed."; return 1
}
# as_app <command...> : as the app's account, with a clean environment. Everything written below the app's home goes through this: a link the app planted there then leads only
# where that account can write by itself. (No redirect of the caller's into that tree: root would open it.)
as_app() { (cd / && exec runuser -u "$APP_U" -- env -i "PATH=$PATH" "HOME=$APP_HOME" "$@"); }
# app_dirs <mode> <directory...> : directories of the app's tree, made by the app's account
app_dirs() { as_app install -d -m "$@" || { echo "install: $APP_U could not prepare ${*:2}: a link, or a folder of another owner, is in the way"; return 1; }; }
# memory_release_or_refuse <tree> <memory: yes|no> <who> : a release without hms cannot serve an install with the memory service connected. ops/install.sh and ops/deploy.sh ask before
# they change anything (2026-12-25: an update stopped half way at ops/memory/install.sh, and a later system restart started the unfinished version).
memory_release_or_refuse() {
  [ "$2" = yes ] && [ ! -x "$1/bin/hms" ] || return 0
  MEMORY_REFUSAL="the memory service is connected on this install, and this release carries no memory service ($1/bin/hms is missing or not executable). Build the release with it: HMS_REPO=<checkout of harness-memory> ops/release-build.sh <out dir>"
  echo "$3: REFUSED: $MEMORY_REFUSAL. Nothing was deployed."; return 1
}
# env_files <dir> : this install's app.env and broker.env, whole, into <dir>: only what AO needs before its database is up (addresses, directories, sockets, the walls, the pinned images),
# no secret. ops/deploy.sh renders them on every deploy from the names above and ops/pins.txt (a pin bump reaches them) and replaces them when they differ; what an admin changes is in
# AO's settings (R9), never here. With ACCESS=tailscale an install without a serve entry (an instance) listens on the box's tailnet address too; without one it refuses,
# so a deploy never takes it off the tailnet. Production (SERVE_PORT) listens on loopback only: its one way in is the https serve entry (tailscale serve :$SERVE_PORT, ops/install.sh),
# so there is no second, plain-http origin on the tailnet (owner, 2026-11-14).
env_files() {
  local listen=127.0.0.1:$APP_PORT ts mem=""
  [ "$MEMORY" != yes ] || mem=http://127.0.0.1:$HMS_PORT   # empty: no memory service (AO_MEMORY_URL= turns memory off in the app and the broker)
  if [ "$ACCESS" = tailscale ] && [ -z "$SERVE_PORT" ]; then
    ts=$(tailscale ip -4 2>/dev/null | head -n 1 || true)
    [ -n "$ts" ] || { echo "env: the access is tailscale, but this box has no tailnet address (tailscale ip -4), so AO would listen on loopback only. Join the tailnet first (ops/install.sh --tailscale-authkey <file>), or choose ops/install.sh --access local. Nothing was changed."; return 1; }
    listen=$ts:$APP_PORT,$listen
  fi
  { echo "# $ETC/app.env: rendered by ops/deploy.sh from ops/instance.sh and ops/pins.txt at every deploy; an edit here is replaced (settings an admin changes are in AO's settings)"
    printf '%s\n' "AO_LISTEN=$listen" "AO_DSN=$DSN" AO_WALLS=1 "AO_NET_BASE=$NET_BASE" "AO_SQUID=$SQUID_PREFIX-squid" "AO_LISTS=$APP_HOME/squid/lists" "AO_SOCKET_ROOT=$APP_HOME/run" \
      "AO_ADMIN_SOCK=$APP_HOME/run/admin/broker.sock"
    # an instance names everything the production defaults of cmd/ao would point at the production install
    [ -z "$N" ] || printf '%s\n' "AO_INSTANCE=$INST_LABEL" "AO_RUNDIR=$APP_HOME/runs" "AO_DEPUTY_TOOLS_LISTEN=127.0.0.1:$DEPUTY_PORT" "AO_BAO_ADDR=$BAO_ADDR"
    printf '%s\n' "AO_SKILLS_DIR=$APP_HOME/skills" "AO_SKILLS_SCRIPT=$LIVE/current/app/bin/skills.sh" "AO_ARTIFACTS=$APP_HOME/artifacts" "AO_GIT_DIR=$APP_HOME/git" "AO_GITSYNC_SCRIPT=$LIVE/current/app/bin/gitsync.sh" "AO_CONFIG_SCRIPT=$LIVE/current/app/bin/config-commit.sh" \
      "AO_SECCOMP_BROWSER=$APP_HOME/seccomp/browser.json"
    [ -z "$WATCHDOG" ] || echo "AO_WATCHDOG_HEARTBEAT=$APP_HOME/run/watchdog-heartbeat"   # the watchdog timer (ops/install.sh)
    printf '%s\n' "AO_MEMORY_URL=$mem" "AO_HOLDER_IMAGE=${IMG_ALPINE:?pins first}" "AO_BUILDER_IMAGE=${IMG_BUILDER:?pins first}" "AO_BUILD_DIR=$APP_HOME/builds" "AO_GIT_IMAGE=${IMG_TOOLS_GIT:?pins first}"
  } > "$1/app.env"
  { echo "# $ETC/broker.env: rendered by ops/deploy.sh from ops/instance.sh at every deploy; an edit here is replaced"
    printf '%s\n' "AO_DSN=${DSN/user=ao_app/user=ao_broker}" "AO_ADMIN_SOCK=$APP_HOME/run/admin/broker.sock" "AO_BAO_DIR=$BRK_HOME/approle" "AO_BAO_ADDR=$BAO_ADDR" "AO_MEMORY_URL=$mem"
    # the code host's webhook deliveries (cmd/ao-broker, pkg/broker webhook.go): loopback only, as Forgejo runs on this box (its ALLOWED_HOST_LIST=loopback is the owner's step)
    echo "AO_WEBHOOK_ADDR=127.0.0.1:${WEBHOOK_PORT:?}"
    [ -z "$N" ] || echo "AO_MEMORY_TOKENS_DIR=$BRK_HOME/hms-tokens"
    [ "$MEMORY" != yes ] || echo "AO_HMS_CURATE_SOCK=/run/$U_HMS-curate.sock"   # the memory service's curation (ops/memory/install.sh)
  } > "$1/broker.env"
}
