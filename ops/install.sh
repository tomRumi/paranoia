#!/usr/bin/env bash
# ops/install.sh : the one-command install of one named AO on a box (LLD 3.1, R45), as root, from a release (ops/release.sh). Idempotent: a second run changes nothing and says so in
# RESULT lines. What every install on the box shares is ops/box.sh's. The names, and what tells production from an instance, are ops/instance.sh's table.
#   install.sh [options]                                 production, the install named app (ops/instance.sh's names with AO_INST empty: /etc/ao_app, /srv/ao_app, port 8310, ...), product profile
#   install.sh --profile devbox <public key of the CI user> [options]   production with the dev-box layer: the box that builds Paranoia itself (this repository's own box)
#   install.sh --instance <name> [options]               a second install on this box, every name with the suffix (R13)
#   install.sh --uninstall-instance <name>               removes what --instance <name> made, and nothing else (refused without that instance's marker file)
# Options:
#   --port <base>        an instance's port block (app, +1 deputy tools, +2 OpenBao, +3 its cluster port, +4 hms, +5 ntfy, +6 Postgres, +7 the broker's webhook listener: ops/instance.sh PORT_OFFSETS); default the first free block of 8440..8490
#   --restore <owner-config dir> <bao snapshot> <static seal key file>   a fresh install that then holds the saved config, vault and (with --wiki) memory: ao config import, raft snapshot restore
#   --bao-admin <dir>    with --restore: admin-role-id and admin-secret-id of the vault the snapshot is of (the snapshot brings its own logins; this is root's one into it)
#   --restore-data <unpacked snapshot> <keys>   ops/restore.sh's: the vault is restored from the snapshot, and its data is loaded before the app's first start
#   --seal-key-id <id>   the id the snapshot's vault knows its seal key by (default ao-static-1)
#   --config <dir>       a owner-config directory to import without a restore
#   --wiki <dir>         a checkout of the memory repository (hms memory/) to start a new memory home from
#   --never-hosts <file> the never list (the hosts no run may ever reach), written to $ETC/never-hosts. Without it a new production install gets a file that says none was given,
#                        a new instance a copy of the production one; a list that is there stays (the setting in AO is seeded from it at each deploy)
#   --access local|tailscale  how AO, Forgejo and ntfy are reached (R40), recorded once as AO_ACCESS in $ETC/instance.env (ops/instance.sh). local: loopback only, through an SSH
#                        tunnel; nothing of tailscale is needed, installed or joined. tailscale: AO also on the box's tailnet address, AO, Forgejo and ntfy behind `tailscale serve`.
#                        Not given: the recorded choice stays; a new install is local. A different one changes it (and deploys again, so the listen address follows).
#   --profile product|devbox  what production is (ops/instance.sh PROFILE), recorded once as AO_PROFILE in $ETC/instance.env. product: the product alone, from a release with
#                        prebuilt binaries (ops/release-build.sh): no Go, no CI user or timer, no Forgejo runner. devbox: the product plus the CI user ao_ci (its key is the argument),
#                        its nightly timer, the Forgejo runner and root's Go. Not given: the recorded one stays; unrecorded, a box with ao_ci or an install from before is devbox,
#                        a fresh box product. A change between them is refused (the dev-box layer is not removed by a script).
#   --ollama yes|no      Ollama and its embed model for memory search (default: devbox yes, product no: hms answers by keyword without it); --forgejo yes|no: the bundled Forgejo
#                        (D-6, default yes: today's only code-host connector is Forgejo's). Each is recorded (AO_OLLAMA, AO_FORGEJO); a part that is there is never removed.
#   --memory yes|no      the memory service harness-memory (hms), a product of its own: Paranoia works without it (default no; recorded as AO_MEMORY). Later, the Memory
#                        page's "Connect harness-memory" (or the deputy-owner) attaches it without a reinstall (ops/memory/attach.sh).
#                        On a product install, yes also makes the bot paranoia-bot and registers the code host forgejo with its token (ops/forgejo/bot.sh).
#   --test-modules       a test install (the CI acceptance VM): the product's test modules (seed/connectors: the fake connector and the fake model provider) are installed with
#                        the connectors at each deploy (ops/install-connectors.sh --with-test-modules), and with the bundled Forgejo the acceptance's fixture repositories
#                        (ops/forgejo/acceptance-fixture.sh: the code host's acceptance-app and the skill source acceptance-skills), and the test tool server on 127.0.0.1:8314
#                        (ci/fake/testmcp.py, ops/units/ao-testmcp.service). Recorded once as AO_TEST_MODULES=yes; production never passes it.
#   --box                runs ops/box.sh first (installs what the box lacks); on a fresh box it is the default
#   --tailscale-authkey <file>  for ops/box.sh with --access tailscale: joins the box to the tailnet when it is not on one (read by tailscale, never on an argv)
#   --forgejo-url <url>  written once into the settings (R9); --serve-port <n>: the tailscale serve https port for AO of an install that has one (production, default 8443)
# Every unit and script comes from the release (LLD 3.2). Every download is checked against ops/pins.txt. No secret is printed or put on an argv.
set -euo pipefail
# the pins are exported: every child script (Forgejo, its runner, squid, OpenBao, memory, deploy) reads them from the environment or sources them itself, so they reach each one
R=$(cd "$(dirname "$0")/.." && pwd); set -a; . "$R/ops/pins.txt"; set +a
TESTMODS_SET="" PROFILE_SET="" OLLAMA_SET="" FORGEJO_SET="" MEMORY_SET="" N="" CI_KEY="" PORT="" RCFG="" RSNAP="" RKEY="" RADM="" CFG="" WIKI="" NEVER_SRC="" TS_KEY="" FORGEJO_URL_SET="" SERVE_SET="" UNINSTALL="" ACCESS_SET="" BOX="" RDATA="" RKEYS=""
while [ $# -gt 0 ]; do
  case $1 in
    --instance) N=${2:?--instance needs a name}; shift 2;;
    --uninstall-instance) UNINSTALL=${2:?--uninstall-instance needs a name}; shift 2;;
    --port) PORT=${2:?}; shift 2;;
    --restore) RCFG=${2:?}; RSNAP=${3:?}; RKEY=${4:?--restore <owner-config dir> <bao snapshot> <static seal key file>}; shift 4;;
    --restore-data) RDATA=${2:?}; RKEYS=${3:?--restore-data <unpacked snapshot> <keys>}; shift 3;;
    --bao-admin) RADM=${2:?}; shift 2;;
    --seal-key-id) export SEAL_KEY_ID=${2:?}; shift 2;;
    --config) CFG=${2:?}; shift 2;;
    --wiki) WIKI=${2:?}; shift 2;;
    --never-hosts) NEVER_SRC=${2:?}; shift 2;;
    --tailscale-authkey) TS_KEY=${2:?}; shift 2;;
    --forgejo-url) FORGEJO_URL_SET=${2:?}; shift 2;;
    --serve-port) SERVE_SET=${2:?}; shift 2;;
    --box) BOX=yes; shift;;
    --test-modules) TESTMODS_SET=yes; shift;;
    --profile) PROFILE_SET=${2:?--profile product|devbox}; case $PROFILE_SET in product|devbox) ;; *) echo "install: --profile is product or devbox"; exit 2;; esac; shift 2;;
    --ollama|--forgejo|--memory) v=${2:?$1 yes|no}; case $v in yes|no) ;; *) echo "install: $1 is yes or no"; exit 2;; esac; case $1 in --ollama) OLLAMA_SET=$v;; --forgejo) FORGEJO_SET=$v;; *) MEMORY_SET=$v;; esac; shift 2;;
    --access) ACCESS_SET=${2:?--access local|tailscale}; case $ACCESS_SET in local|tailscale) ;; *) echo "install: --access is local or tailscale"; exit 2;; esac; shift 2;;
    --*) echo "install: unknown option $1"; exit 2;;
    *) [ -z "$CI_KEY" ] || { echo "install: one public key only"; exit 2; }; CI_KEY=$1; shift;;
  esac
done
# ---------- removal of one instance: only what --instance made ----------
if [ -n "$UNINSTALL" ]; then
  export AO_INST=$UNINSTALL; . "$R/ops/instance.sh"
  [ -n "$N" ] && [ -f "$MARKER" ] && grep -qx "AO_INSTANCE_OF=$N" "$MARKER" || { echo "uninstall: $ETC/instance.env does not mark '$UNINSTALL' as an instance install; nothing removed"; exit 1; }
  for u in $U_APP $U_BRK $U_HMS $U_NTFY $U_BAO paranoia-settle-$N; do systemctl disable --now $u.service >/dev/null 2>&1 || true; rm -f /etc/systemd/system/$u.service; done
  for u in $APP_U $BRK_U $HMS_U $NTFY_U $EXP_U; do
    id "$u" >/dev/null 2>&1 || continue
    loginctl disable-linger "$u" 2>/dev/null || true; loginctl terminate-user "$u" 2>/dev/null || true; pkill -KILL -u "$u" 2>/dev/null || true; sleep 1
    userdel "$u" && echo "uninstall: user $u removed"
  done
  pg_lsclusters -h | awk -v c="$PG_CLUSTER" '$2==c' | grep -q . && pg_dropcluster --stop "$POSTGRES_MAJOR" "$PG_CLUSTER" && echo "uninstall: Postgres cluster $PG_CLUSTER removed"
  for p in "$CRED" /srv/ao_$N /etc/ao_$N /root/ao_$N; do case $p in *ao_$N*) rm -rf "$p";; *) echo "uninstall: $p is not an instance path; left";; esac; done
  case $LIVE in */paranoia-live/$N) rm -rf "$LIVE";; esac   # its versions (ops/versions.sh)
  rm -f "$STATE/deployed.$APP_U" "$STATE/deployed.$APP_U.new"   # root's record: a later instance of this name is a first deploy
  systemctl daemon-reload; echo "RESULT uninstalled=$N"; exit 0
fi

# ---------- which install: its names, the release it takes, a new instance's ports ----------
[ -z "$N" ] || export AO_INST=$N
. "$R/ops/instance.sh"   # validates an instance's name; reads its marker when there is one
if [ -n "$RDATA" ]; then
  [ -z "$N$RCFG" ] || { echo "install: --restore-data is ops/restore.sh's, for the production install"; exit 2; }
  . "$R/ops/backup-parts.sh"; RSNAP=$RDATA$STAGE_DIR/vault.snap RKEY=$RKEYS/seal.key RADM=$RKEYS; SEAL_KEY_ID=$(cat "$RKEYS/seal.id"); export SEAL_KEY_ID
fi
[ -z "$MAIN_ONLY" ] || { . "$R/ops/main-only.sh"; main_release_or_refuse "$R" install || { echo "install: use --instance <name> for a test install (any release)."; exit 1; }; }
# the profile (production only, ops/instance.sh PROFILE): product, or devbox, which adds the CI user (its key is the argument). product -> devbox adds the dev-box layer; devbox -> product
# is refused, since no script removes that layer.
if [ -n "$N" ]; then [ -z "$PROFILE_SET$OLLAMA_SET$FORGEJO_SET$MEMORY_SET" ] || { echo "install: --profile, --ollama, --forgejo and --memory are production's: an instance shares its box's parts"; exit 2; }
else
  recp=$(rec_of AO_PROFILE); WANT_PROFILE=${PROFILE_SET:-$PROFILE}
  if [ "$WANT_PROFILE" = product ] && { [ "$recp" = devbox ] || id ao_ci >/dev/null 2>&1; }; then
    echo "install: REFUSED: this box is a dev box (${recp:+AO_PROFILE=$recp in $MARKER, }the CI user ao_ci $(id ao_ci >/dev/null 2>&1 && echo exists || echo 'is not there')): no script removes the dev-box layer, so it stays devbox. Nothing was changed."; exit 1
  fi
fi
if [ -z "$N" ] && [ "$WANT_PROFILE" = devbox ]; then
  [ -n "$CI_KEY" ] || { echo "usage: install.sh [--profile product] [options] | install.sh --profile devbox <public key of the CI user> [options] | install.sh --instance <name> [options] | install.sh --uninstall-instance <name>"; exit 2; }
  printf '%s\n' "$CI_KEY" | ssh-keygen -l -f - >/dev/null 2>&1 && [ "$(printf '%s\n' "$CI_KEY" | wc -l)" = 1 ] || { echo "install: the argument is not one public key line"; exit 1; }
else [ -z "$CI_KEY" ] || { echo "install: only the devbox profile has a CI user (--profile devbox); no key is taken"; exit 2; }; fi
# the memory service this run will have connected (the recorded or given choice; --wiki brings it): the release must carry it, asked before anything is recorded or changed
mem=${MEMORY_SET:-$MEMORY}; [ -z "$WIKI" ] || [ -n "$MEMORY_SET" ] || mem=yes; [ -z "$N" ] || mem=yes
memory_release_or_refuse "$R" "$mem" install || exit 3
record_or_refuse install || exit 3
# what the owner reads (journey 1.1): the whole output goes to a log, and the console gets it through ops/install-console.sh: one URL, the first-run link (access_url), not the
# address of every service the steps start. The log keeps every line as it was said, except the vault keys' block (ops/install-keys.sh), which goes to the terminal only.
LOG=/var/log/paranoia-install${N:+-$N}.log; { : >> "$LOG" && chmod 0600 "$LOG"; } 2>/dev/null || LOG=/dev/null
exec 3>&1   # the terminal this install was started on: the vault keys' block goes to it and never through the tee into the log (below)
# Ctrl-C, a closed terminal or a TERM reaches every process of this install: the ones that carry the output stay until their writers close, so the last words still get through
trap '' INT TERM HUP PIPE   # inherited by the two that are started here
exec > >(tee -a "$LOG" | bash "$R/ops/install-console.sh") 2>&1
trap - INT TERM HUP PIPE
echo "RESULT install_log=$LOG (every line of this install, with the addresses of the services it started)"
T0=$(date +%s); phase() { echo "install: [$(date -u +%T) +$(($(date +%s) - T0))s] $*"; }   # the log's clock: one line per phase
compgen -G '/etc/ao_*/app.env' >/dev/null || BOX=yes   # a fresh box (the box step's default, below): no install on it has an app.env yet, which every deploy writes
if [ -z "${APP_PORT:-}" ]; then   # a new instance: the first free port block and run network base (production's are in the table)
  used() { grep -q . < <(ss -Htln "sport = :$1") || grep -qs "^AO_PORT=$1$" /etc/ao_*/instance.env; }
  if [ -z "$PORT" ]; then for b in $(seq 8440 10 8490); do ok=1; for o in $PORT_OFFSETS; do used $((b+o)) && ok=0; done; [ $ok = 1 ] && { PORT=$b; break; }; done; fi
  [ -n "$PORT" ] || { echo "install: no free port block in 8440..8490; give --port"; exit 1; }
  for o in $PORT_OFFSETS; do ! used $((PORT+o)) || { echo "install: port $((PORT+o)) is in use; give another --port"; exit 1; }; done
  taken=" $({ sed -n 's/^AO_NET_BASE=//p' /etc/ao_*/instance.env 2>/dev/null || true; } | tr '\n' ' ')"   # 10.90 is production's, 10.91 CI's
  NB=""; for i in $(seq 92 99); do case $taken in *" 10.$i "*) ;; *) NB=10.$i; break;; esac; done
  [ -n "$NB" ] || { echo "install: no free run network base in 10.92..10.99"; exit 1; }
  install -d -m 0755 $ETC
  printf 'AO_INSTANCE_OF=%s\nAO_PORT=%s\nAO_NET_BASE=%s\nmade=%s release=%s\n' "$N" "$PORT" "$NB" "$(date -u +%FT%TZ)" "$(cat "$R/REVISION")" > "$MARKER"
  echo "install: instance $N, ports $PORT..$((PORT+${PORT_OFFSETS##* })), run networks $NB"
  . "$R/ops/instance.sh"
fi
[ -z "$SERVE_PORT" ] || SERVE_PORT=${SERVE_SET:-$SERVE_PORT}
# the access choice (R40): recorded once in $MARKER; ops/instance.sh reads it (ACCESS, the recorded one or its rule for an install from before), everything below follows ACCESS
rec=$(sed -n 's/^AO_ACCESS=//p' "$MARKER" 2>/dev/null || true); acc_changed=no
want=${ACCESS_SET:-$ACCESS}
[ -z "$TS_KEY" ] || [ -n "$BOX" ] || { echo "install: --tailscale-authkey is for the box step (ops/box.sh): add --box"; exit 1; }
if [ "$rec" != "$want" ]; then
  if [ -n "$rec" ]; then echo "install: the access changes from $rec to $want (--access $want)"; acc_changed=yes; else echo "install: access $want recorded in $MARKER"; fi
  install -d -m 0755 $ETC; { grep -v '^AO_ACCESS=' "$MARKER" 2>/dev/null || true; echo "AO_ACCESS=$want"; } > "$MARKER.new"; mv -f "$MARKER.new" "$MARKER"
  . "$R/ops/instance.sh"
fi
echo "RESULT access=$ACCESS"
# the profile and the two optional box parts, recorded the same way (production only; ops/instance.sh reads them, ops/box.sh follows them)
record() { install -d -m 0755 $ETC; { grep -v "^$1=" "$MARKER" 2>/dev/null || true; echo "$1=$2"; } > "$MARKER.new"; mv -f "$MARKER.new" "$MARKER"; }
if [ -z "$N" ]; then
  # a recorded choice that changes on an install that has one (the dev-box layer added, --ollama yes later) changes the box: the box step runs (--box), not only its check
  [ "$(rec_of AO_PROFILE)" = "$WANT_PROFILE" ] || { echo "install: profile $WANT_PROFILE recorded in $MARKER${recp:+ (was $recp: the dev-box layer is added)}"; [ -z "$recp" ] || BOX=yes; record AO_PROFILE "$WANT_PROFILE"; . "$R/ops/instance.sh"; }
  OLLAMA=${OLLAMA_SET:-$OLLAMA} FORGEJO=${FORGEJO_SET:-$FORGEJO} MEMORY=${MEMORY_SET:-$MEMORY}
  [ -z "$WIKI" ] || [ -n "$MEMORY_SET" ] || MEMORY=yes   # a restore that brings memory notes (--wiki) attaches the memory service
  [ -z "$WIKI" ] || [ "$MEMORY" = yes ] || { echo "install: --wiki restores memory notes, and --memory no keeps the memory service out: give one of them"; exit 2; }
  # an upgrade that attaches the memory service tries it: ops/deploy.sh records it once the new version is healthy
  [ "$MEMORY" != yes ] || [ "$(rec_of AO_MEMORY)" = yes ] || [ "$PROFILE" != product ] || ! deployed || [ "$(deployed_rev)" = "$(cat "$R/REVISION")" ] || export PARANOIA_MEMORY=yes
  for kv in AO_OLLAMA=$OLLAMA AO_FORGEJO=$FORGEJO ${PARANOIA_MEMORY:-AO_MEMORY=$MEMORY}; do [[ $kv == *=* ]] || continue; o=$(rec_of ${kv%%=*}); [ "$o" = "${kv#*=}" ] || { [ -z "$o" ] || BOX=yes; record ${kv%%=*} ${kv#*=}; echo "install: ${kv} recorded in $MARKER"; }; done
  . "$R/ops/instance.sh"; [ -z "$SERVE_PORT" ] || SERVE_PORT=${SERVE_SET:-$SERVE_PORT}
  echo "RESULT profile=$PROFILE ollama=$OLLAMA forgejo=$FORGEJO memory=$MEMORY"
fi
# the test modules (a test install only): recorded once, like the choices above; the deploy reads it (ops/instance.sh TEST_MODULES)
if [ -n "$TESTMODS_SET" ] && [ "$TEST_MODULES" != yes ]; then record AO_TEST_MODULES yes; . "$R/ops/instance.sh"; [ -z "$SERVE_PORT" ] || SERVE_PORT=${SERVE_SET:-$SERVE_PORT}; echo "install: AO_TEST_MODULES=yes recorded in $MARKER"; fi
echo "RESULT test_modules=$TEST_MODULES"
[ -z "$NEVER_SRC" ] || [ -f "$NEVER_SRC" ] || { echo "install: --never-hosts $NEVER_SRC is not a file"; exit 1; }
if [ -n "$RCFG" ]; then
  [ -d "$RCFG" ] && [ -s "$RSNAP" ] && [ -s "$RKEY" ] || { echo "install: --restore needs a config directory, a snapshot file and a seal key file"; exit 1; }
  [ -n "$RADM" ] || { echo "install: --restore needs --bao-admin <dir>: the restored vault answers only its own logins"; exit 1; }
fi

# ---------- an upgrade by hand replaces parts of the release before ops/deploy.sh runs: its ending is told like a deploy's (ops/outcome.sh) ----------
UPG= APPDONE= dout=
prev=$(deployed_rev)
step() { [ -z "$UPG" ] || { STEP=$1; [ "${2:-}" = check ] || CHANGED=1; }; }   # what is being done; "check": it changes nothing
part() { [ -z "$UPG" ] || { step "updating the $1"; REPLACED="${REPLACED:+$REPLACED, }$1"; }; }   # said before the step: one that stops half way has changed it
on_exit() {
  local rc=$?; set +e; trap - EXIT; trap '' TERM INT HUP PIPE   # a second Ctrl-C, or a reader of the output that is gone, does not stop the status from being written
  # a deploy that was killed left its mark (ops/versions.sh): the previous version is put back from here, and that run says how it ended
  local settled=
  if [ -n "$dout" ] && [ -f "$LIVE/mark" ]; then settled=1; PARANOIA_DEPLOY_REPLACED=${REPLACED:-} bash "$R/ops/settle.sh" full; fi
  # a deploy that wrote how it ended has told it, unless a step after it stopped
  if [ -n "$UPG" ] && [ -z "$settled" ] && [ "$rc" != 0 ] && { [ -n "$APPDONE" ] || [ -z "$dout" ] || [ ! -s "$dout.outcome" ]; }; then
    if [ -n "$APPDONE" ]; then NOTES=" ops/install.sh stopped while $STEP (exit $rc): run it again once the cause is fixed."; outcome_end 4
    else
      # deploy.sh was started, did not refuse (3) and left no words (killed, or they could not be written): what it changed is known only to it, so nothing is claimed
      [ -z "$dout" ] || [ "$rc" = 3 ] || { STEP="running ops/deploy.sh"; DONE_WORDS="ops/deploy.sh left no words about how it ended: the programs may already be this release's and the database may be migrated (docs/install.md, section 5)."; }
      outcome_end "$rc"; rc=$END_RC; fi
  fi
  [ -z "$dout" ] || rm -f "$dout" "$dout.outcome"
  exit "$rc"
}
trap on_exit EXIT; trap 'exit 143' TERM; trap 'exit 130' INT; trap 'exit 129' HUP
if deployed && [ "$prev" != "$(cat "$R/REVISION")" ]; then . "$R/ops/outcome.sh"; UPG=1 rev=$(cat "$R/REVISION") prevrev=$prev; fi
# VERSIONED: this run's deploy switches the whole version (ops/versions.sh), so what belongs to the version is left to it: a part put in place here would not go back with it
VERSIONED=; [ -z "$UPG" ] || [ "$PROFILE" != product ] || VERSIONED=1

# ---------- the box (ops/box.sh): run first with --box, the default on a fresh box (above); else only checked, so an instance never changes it ----------
phase box
step "checking the box" check
[ -z "$BOX" ] || part "box setup"
ACCESS=$ACCESS TS_KEY=$TS_KEY BOX_CHECK=$([ -n "$BOX" ] || echo 1) bash "$R/ops/box.sh"
[ "$ACCESS" = local ] || TS_HOST=$(tailscale status --json | jq -r '.Self.DNSName' | sed 's/\.$//')

# ---------- users: linger on (rootless podman and user units need no login); subordinate ids from the table's start, else useradd's from /etc/login.defs, never overlapping ----------
phase users
step "preparing users and directories"
[ -d "${APP_HOME%/*}" ] || install -d -o root -g root -m 0755 "${APP_HOME%/*}"   # an instance's /srv/ao_<name>
mkuser() { # name home [subuid start]
  id "$1" >/dev/null 2>&1 || useradd -m -d "$2" -s "$USER_SHELL" ${3:+-K SUB_UID_MIN=$3 -K SUB_UID_MAX=$(($3+65535)) -K SUB_GID_MIN=$3 -K SUB_GID_MAX=$(($3+65535))} "$1"
  loginctl enable-linger "$1"
  grep -q "^$1:${3:+$3:}" /etc/subuid || { echo "install: $1 has no subordinate ids${3:+ at $3}"; exit 1; }
}
mkuser $APP_U $APP_HOME $SUBUID_APP; mkuser $BRK_U $BRK_HOME $SUBUID_BRK
[ -z "$CI_USER" ] || mkuser ao_ci /srv/ao_ci 850000   # root-ok: useradd makes the CI user's home
id -nG $APP_U | tr ' ' '\n' | grep -qx systemd-journal || usermod -aG systemd-journal $APP_U   # read-only journals for the deputy-owner's read_journal: the group reads every system unit's journal, and the tool reads only the units pkg/deputy/tools UnitsFor names, by code (decisions D6, D9)

# ---------- directories ($ETC is made with the access record above) ----------
# (below the app's home everything is made by the app's account: a link planted there leads only where it can write by itself)
app_dirs 0755 $APP_HOME/{bin,harness,envs,residents,chats,git,skills,artifacts,run,backups,trash,squid,seccomp,run/admin}
install -d -o root -g $BRK_U -m 0750 $BRK_HOME/bin $BRK_HOME/connectors   # the app's user cannot write here
install -d -o $BRK_U -g $BRK_U -m 0700 $BRK_HOME/connector-work   # the connectors' working directories (design 4.6)
as_app setfacl -m u:$BRK_U:rwx $APP_HOME/run/admin   # after the chmod: install -d sets the ACL mask to the group bits, which would hide this entry; the broker creates its admin socket here
as_app setfacl -m u:$BRK_U:x $APP_HOME; as_app setfacl -m u:$BRK_U:rwx $APP_HOME/run
as_app setfacl -d -m u:$BRK_U:rwx $APP_HOME/run
if [ -n "$CI_USER" ]; then
  # the CI user's home is its own: root touches /srv/ao_ci only as that user (R15)
  # (ao_app no longer reads /srv/ao_ci/data: the CI of record is the code host, see pkg/ops ci.go)
  sudo -u ao_ci -H bash -c 'cd /srv/ao_ci && mkdir -p src data tools tmpfs'
  TMPFS=/srv/ao_ci/tmpfs   # root-ok: systemd mounts it (a path name in the unit, no file root opens)
  unit=$(systemd-escape -p --suffix=mount "$TMPFS")   # the tmpfs for CI test data (disk-full tests): 256 MB, mounted by a unit
  printf '[Unit]\nDescription=Agent Orchestrator CI test data (256 MB tmpfs)\n[Mount]\nWhat=tmpfs\nWhere=%s\nType=tmpfs\nOptions=size=256m,mode=0750,uid=%s,gid=%s\n[Install]\nWantedBy=local-fs.target\n' \
    "$TMPFS" "$(id -u ao_ci)" "$(id -g ao_ci)" > /etc/systemd/system/$unit.new
  if put_new /etc/systemd/system/$unit 0644; then systemctl daemon-reload; fi
  systemctl enable --now "$unit" >/dev/null 2>&1
  # ao_ci logs in with its own key only (the admin's key must not reach the user that runs unreviewed code); written as ao_ci, mode 600
  printf '%s\n' "$CI_KEY" | sudo -u ao_ci -H bash -c 'umask 077; mkdir -p /srv/ao_ci/.ssh && cat > /srv/ao_ci/.ssh/authorized_keys.new && mv -f /srv/ao_ci/.ssh/authorized_keys.new /srv/ao_ci/.ssh/authorized_keys'
  # Go: one copy, root's (ops/build.sh installs it at the pin with the release). The CI user runs it and cannot change it; there is no Go of its own for root to run.
  echo "RESULT ci_go=$(cd / && sudo -u ao_ci /usr/local/lib/paranoia/go/bin/go version 2>&1)"
  # the CI user units of ao_ci (ops/install-ci-units.sh; ops/deploy.sh runs the same step)
  part "CI units"
  bash "$R/ops/install-ci-units.sh"
fi

# ---------- env files: ops/deploy.sh renders app.env and broker.env whole at each deploy (ops/instance.sh env_files); the never list is made here ----------
# the never list: the hosts no run may ever reach (ops/deploy.sh refuses without the file). Given: written. Not given: a list that is there stays; a new install gets a copy of
# production's (/etc/ao_app, ops/instance.sh) when there is one, else a file that says none was given.
if [ -n "$NEVER_SRC" ]; then
  cp "$NEVER_SRC" $ETC/never-hosts.new; if put_new $ETC/never-hosts 0644; then echo "install: $ETC/never-hosts written from $NEVER_SRC"; fi
elif [ ! -f $ETC/never-hosts ]; then
  if [ -f /etc/ao_app/never-hosts ]; then install -m 0644 /etc/ao_app/never-hosts $ETC/never-hosts
  else printf '# no never list was given to ops/install.sh (--never-hosts <file>): no host is listed. One host per line; the owner edits the list in Setup.\n' > $ETC/never-hosts; fi
  chmod 0644 $ETC/never-hosts; echo "install: $ETC/never-hosts made"
fi

# ---------- Postgres: the box's main cluster (production), or a cluster of the install's own (an instance: its roles cannot reach another install's database) ----------
phase postgres
step "preparing the database"
if [ "$PG_CLUSTER" != main ]; then
  pg_lsclusters -h | awk -v c="$PG_CLUSTER" '$2==c' | grep -q . || { pg_createcluster "$POSTGRES_MAJOR" "$PG_CLUSTER" -p "$PG_PORT" >/dev/null; echo "install: Postgres cluster $POSTGRES_MAJOR/$PG_CLUSTER on port $PG_PORT"; }
  # peer login with a map: only this install's users, as the roles the migrations grant to
  C=/etc/postgresql/$POSTGRES_MAJOR/$PG_CLUSTER; ch=no
  printf '# ops/install.sh: instance %s. Unix socket only, peer.\nlocal all postgres peer\nlocal all all peer map=ao\n' "$N" > $C/pg_hba.conf.new
  printf '# ops/install.sh: instance %s\nao %s ao_app\nao %s ao_broker\nao %s ao_export\n' "$N" "$APP_U" "$BRK_U" "$EXP_U" > $C/pg_ident.conf.new
  for f in pg_hba.conf pg_ident.conf; do if put_new $C/$f 0640 postgres:postgres; then ch=yes; fi; done
  systemctl enable --now "$PG_UNIT" >/dev/null 2>&1
  [ $ch = no ] || systemctl reload "$PG_UNIT"
  for _ in $(seq 1 30); do pgsu 'select 1' >/dev/null 2>&1 && break; sleep 1; done
fi
if [ "$(pgsu "select 1 from pg_roles where rolname='ao_app'")" != 1 ]; then
  pgsu 'CREATE ROLE ao_owner NOLOGIN'; pgsu 'CREATE ROLE ao_app LOGIN'; pgsu 'CREATE ROLE ao_broker LOGIN'
fi
[ "$(pgsu "select 1 from pg_database where datname='$DB'")" = 1 ] || pgsu "CREATE DATABASE $DB"
pgsu "GRANT CREATE ON DATABASE $DB TO ao_owner"
pgsu "GRANT CONNECT ON DATABASE $DB TO ao_app, ao_broker"
[ "$(pgsu "select 1 from pg_auth_members m join pg_roles r on r.oid=m.roleid join pg_roles u on u.oid=m.member where r.rolname='ao_owner' and u.rolname='ao_app'")" = 1 ] \
  || pgsu 'GRANT ao_owner TO ao_app WITH INHERIT FALSE, SET TRUE'

# the watchdog (backlog I1.1): a user timer of ao_app, production only (ops/install-watchdog.sh; ops/deploy.sh runs the same step)
[ -n "$VERSIONED" ] || { part "watchdog"; bash "$R/ops/install-watchdog.sh"; }
# the nightly backup (ops/nightly-backup.sh): a root timer, production only (ops/install-backup.sh; ops/deploy.sh runs the same step)
[ -n "$VERSIONED" ] || { part "nightly backup"; bash "$R/ops/install-backup.sh"; }
# the box check (ops/box-check.sh): a root timer at boot and hourly, production only (ops/install-boxcheck.sh; ops/deploy.sh runs the same step)
[ -n "$VERSIONED" ] || { part "box check"; bash "$R/ops/install-boxcheck.sh"; }
echo "RESULT ao_app_journal=$(id -nG $APP_U | tr ' ' '\n' | grep -qx systemd-journal && echo yes || echo no)"

# ---------- OpenBao: its own vault (bootstrap: made, or restored from a snapshot), then the layout AO needs ----------
phase openbao
if [ -n "$VERSIONED" ]; then step "checking the vault" check; else part "vault layout"; fi
BAO_RESTORE_SNAPSHOT=$RSNAP BAO_RESTORE_KEY=$RKEY BAO_RESTORE_ADMIN=$RADM bash "$R/ops/openbao/bootstrap.sh"
[ -n "$VERSIONED" ] || bash "$R/ops/openbao/layout.sh" | sed 's/^/bao layout: /'

# ---------- memory (hms) ----------
phase memory
[ "$MEMORY" != yes ] || [ -n "$VERSIONED" ] || part "memory service"
if [ -n "$VERSIONED" ]; then export HMS_WIKI=$WIKI; echo "RESULT memory=left to the deploy"
elif [ "$MEMORY" = yes ]; then HMS_WIKI=$WIKI bash "$R/ops/memory/install.sh"; else echo "RESULT memory=not connected (--memory yes, or later the Memory page's Connect)"; fi

# ---------- the egress proxy (squid) of the app's user: its files, its unit, and the running proxy serving them (ops/deploy.sh runs the same step) ----------
[ -n "$VERSIONED" ] || { part "egress proxy"; bash "$R/ops/squid/refresh.sh" $APP_U $SQUID_PREFIX $INST_LABEL "$R"; }
echo "RESULT squid=$(asu $APP_U "systemctl --user is-active $SQUID_PREFIX-squid.service" 2>&1)"

# ---------- ntfy: its own server, user and data; the broker's publish token goes into the vault ----------
phase ntfy
# its address (R41 b, ops/instance.sh ntfy_base) is ntfy's base-url and the ntfy_url written once into AO's settings (below)
NTFY_BASE=$(ntfy_base)
[ -n "$VERSIONED" ] || { part "notification server"; bash "$R/ops/install-ntfy.sh"; }   # the server, its binary and unit (ops/deploy.sh runs the same step)
nt() { sudo -u $NTFY_U env NTFY_AUTH_FILE=$NTFY_DIR/auth.db "$ROOTBIN/ntfy" "$@"; }
# The publish token is made with the publisher, once. A vault that already holds a token has an ntfy server already (the first box's runs elsewhere): its token is never replaced,
# except by a restore, whose new ntfy is not the one the restored token was made for.
has_tok=$(BAO_TOKEN=$(bao_admin) BAO_ADDR=$BAO_ADDR bao kv get -mount=agent_orchestrator -field=token services/ntfy >/dev/null 2>&1 && echo yes || echo no)
pub() { case $(nt user list 2>&1 || true) in *"user ao-broker "*) return 0;; esac; return 1; }   # the publisher exists (read whole: grep -q under pipefail can fail its writer)
if ! pub && { [ $has_tok = no ] || [ -n "$RCFG$RDATA" ]; }; then
  NTFY_PASSWORD=$(head -c 24 /dev/urandom | base64 | tr -d '/+=') sudo --preserve-env=NTFY_PASSWORD -u $NTFY_U env NTFY_AUTH_FILE=$NTFY_DIR/auth.db "$ROOTBIN/ntfy" user add --role=user ao-broker >/dev/null
  nt access ao-broker '*' write-only >/dev/null
  tok=$(nt token add ao-broker 2>&1 | grep -o 'tk_[A-Za-z0-9]*' | head -n 1)
  [ -n "$tok" ] || { echo "install: ntfy made no token for ao-broker"; exit 1; }
  printf '%s' "$tok" | BAO_TOKEN=$(bao_admin) BAO_ADDR=$BAO_ADDR bao kv put -mount=agent_orchestrator services/ntfy token=- >/dev/null; unset tok
  echo "install: ntfy publisher ao-broker made; its token is in the vault (agent_orchestrator/services/ntfy, field token)"
fi
[ $has_tok = no ] || [ -n "$RCFG$RDATA" ] || pub || echo "install: the vault already holds an ntfy publish token: this ntfy gets no publisher (the alerts go to the server that token is for)"
echo "RESULT ntfy=$(systemctl is-active $U_NTFY.service) port=$NTFY_PORT"

# ---------- settings written ONCE into AO (R9): the import writes a setting only where no one has set it, so the owner's GUI value, or a restored one, stands ----------
step "writing the first settings"
install -d -m 0755 $ETC/bootstrap
jq -n --arg n "$NTFY_BASE" --arg f "$FORGEJO_URL_SET" '{ntfy_url: $n, backup_max_age_hours: 26} + (if $f == "" then {} else {forgejo_url: $f} end)' > $ETC/bootstrap/settings.json.new
put_new $ETC/bootstrap/settings.json 0644 || true
[ $acc_changed = no ] || echo "install: AO's ntfy address was written once and is not changed here: for --access $ACCESS it is $NTFY_BASE (Settings > Notifications)"

# ---------- the app: binaries, migrate, import, seed, start (ops/deploy.sh): on an install not deployed yet, with config to import, or when the access changed (deploy renders
# app.env, so AO's listen address follows). On a dev box a new release of a deployed install is ops/deploy.sh's alone (its update button, ops/autodeploy.sh). On a product install
# this release, when it is not the deployed one, is the upgrade: the same deploy, whose first step is the backup (ops/backup.sh) and whose failed health check rolls back by
# itself (ops/deploy.sh). The rollback after a healthy upgrade is stated in its RESULT line (docs/install.md). ----------
phase app
# a restore (ops/restore.sh): the database, Forgejo and the files are put back before the app has ever started, so its first start migrates and serves the restored data, paused
[ -z "$RDATA" ] || { step "putting the backup's data back"; bash "$R/ops/restore.sh" load "$RDATA" "$RKEYS"; }
imp=${RCFG:-}; [ -z "$CFG" ] || imp=${imp:+$imp:}$CFG
if [ -n "$imp" ] && [ -f $ETC/imported ]; then echo "install: config was imported at $(cat $ETC/imported); not again (import is for a fresh install)"; imp=""; fi
upgrade=""; ! deployed || [ "$PROFILE" != product ] || [ "$(deployed_rev)" = "$(cat "$R/REVISION")" ] || upgrade=$(deployed_rev)
if deployed && [ -z "$imp" ] && [ $acc_changed = no ] && [ -z "$upgrade" ]; then
  echo "RESULT deploy=skipped (deployed at $(deployed_rev): ops/deploy.sh deploys a release; the settings above are for a fresh install only)"
else
  [ -z "$upgrade" ] || echo "install: upgrade from $upgrade to $(cat "$R/REVISION"): ops/deploy.sh backs up first"
  dout=$(mktemp); step "starting the deploy"
  AO_CONFIG_IMPORT=${imp:+$imp:}$ETC/bootstrap PARANOIA_DEPLOY_REPLACED=${REPLACED:-} PARANOIA_DEPLOY_OUTCOME=$dout.outcome bash "$R/ops/deploy.sh" 2>&1 | (trap '' INT TERM HUP PIPE; exec tee "$dout") || exit $?   # pipefail: the deploy's own exit (3 nothing changed)
  APPDONE=1
  [ -z "$imp" ] || date -u +%FT%TZ > $ETC/imported
  echo "RESULT deploy=done"
  if [ -n "$upgrade" ]; then
    dump=$(sed -n 's/^backup: \(.*\.dump\) [0-9]* bytes$/\1/p' "$dout")
    echo "RESULT upgrade=$upgrade->$(cat "$R/REVISION") backup=${dump:-none}"
    echo "RESULT rollback=bash /usr/local/lib/paranoia/$upgrade/ops/deploy.sh (the previous release, kept by ops/release-recv.sh; it reads this schema when every migration since was additive). Otherwise first restore ${dump:-the backup} (docs/install.md, Rollback)"
  fi
fi
step "setting up what follows the deploy (code host, export role, units, access)"
# ---------- the bundled Forgejo as a code host (design v3 M3 §5.3): a product install with Forgejo gets the bot paranoia-bot, its token in the vault and the code host forgejo
# registered and checked (ops/forgejo/bot.sh, idempotent). A dev box keeps its own accounts (ops/forgejo/accounts.sh); an instance shares its box's Forgejo and registers it by hand.
if [ -z "$N" ] && [ "$PROFILE" = product ] && [ "${FORGEJO:-no}" = yes ]; then bash "$R/ops/forgejo/bot.sh" | sed 's/^forgejo-bot: /install: /'
else echo "RESULT codehost=not made here (${N:+an instance}${N:-profile $PROFILE, forgejo ${FORGEJO:-no}}): register a code host on Integrations, Code hosts"; fi
echo "RESULT broker_unit=$(systemctl is-enabled $U_BRK.service 2>&1)"
echo "RESULT ao_unit=$(systemctl is-enabled $U_APP.service 2>&1)"

# ---------- the export's read-only role (R29 c), on every run once the schema is there (ops/deploy.sh runs it after its migrate as well; it is idempotent) ----------
if [ "$(pgsu "select 1 from pg_namespace where nspname='ao'" -d $DB)" = 1 ]; then bash "$R/ops/config-export-role.sh"; else echo "install: no schema yet (no deploy ran): the export role waits for ops/deploy.sh"; fi

# ---------- the update from the page (ops/autodeploy.sh): production only, from Forgejo's protected main or, without a read credential, from the release's GitHub repository. The units are
# installed; ops/deploy.sh enables the owner's update button (paranoia-deploy-now.path) once there is a source: the read credential (ops/autodeploy-cred.sh) or UPDATE_FROM. The timer stays off (owner's order 2026-11-14): nothing deploys by itself. ----------
if [ -n "$MAIN_ONLY" ]; then
  ch=no; for u in paranoia-autodeploy.service paranoia-autodeploy.timer paranoia-deploy-now.service paranoia-deploy-now.path; do if put_unit "$R/ops/units/$u" $u; then ch=yes; fi; done
  [ $ch = no ] || systemctl daemon-reload
  if [ -s /etc/credstore.encrypted/paranoia-forgejo-read.cred ]; then echo "RESULT autodeploy=installed (timer $(systemctl is-enabled paranoia-autodeploy.timer 2>&1); button: ops/deploy.sh)"
  elif [ -s "$R/UPDATE_FROM" ]; then echo "RESULT autodeploy=installed (from $(head -n 1 "$R/UPDATE_FROM"); button: ops/deploy.sh)"
  else echo "RESULT autodeploy=waiting: no read credential yet (store it once: ops/autodeploy-cred.sh < token)"; fi
fi

# ---------- tailscale serve: an install with a SERVE_PORT (production) and --access tailscale puts AO and ntfy on the tailnet (an https port each; `serve reset` is never run,
# other entries stay). An instance has none: the serve entries are the box's. ----------
served() { tailscale serve status --json 2>/dev/null | jq -r --arg p ":$1" '.Web // {} | to_entries[] | select(.key | endswith($p)) | .value.Handlers["/"].Proxy'; }   # what https :<port> proxies to
if [ -z "$SERVE_PORT" ]; then
  echo "RESULT box_serve=none: an instance does not change the box's serve entries; production would run: tailscale serve --bg --https=<port> http://127.0.0.1:$APP_PORT"
elif [ "$ACCESS" = local ]; then
  # an entry an earlier --access tailscale made (its port, to this AO or this ntfy) goes; no other entry is touched
  for e in "$SERVE_PORT:$APP_PORT" "$NTFY_TS_PORT:$NTFY_PORT"; do
    if command -v tailscale >/dev/null && [ "$(served "${e%%:*}")" = "http://127.0.0.1:${e#*:}" ]; then
      tailscale serve --https="${e%%:*}" off >/dev/null && echo "install: tailscale serve https :${e%%:*} removed (--access local)"
    fi
  done
  echo "RESULT box_serve=none (--access local): ssh -L $APP_PORT:127.0.0.1:$APP_PORT <box>, then http://127.0.0.1:$APP_PORT"
else   # AO, then ntfy: an entry that is there stays, whatever it serves
  for e in "serve:$SERVE_PORT:$APP_PORT" "serve_ntfy:$NTFY_TS_PORT:$NTFY_PORT"; do IFS=: read -r k p t <<<"$e"; have=$(served $p)
    if [ "$have" = "http://127.0.0.1:$t" ]; then echo "RESULT box_$k=https :$p is set (left as it is)"
    elif [ -n "$have" ]; then echo "RESULT box_$k=https :$p serves $have, not 127.0.0.1:$t: left as it is, so that port does not reach it until it is free"
    else tailscale serve --bg --https="$p" "http://127.0.0.1:$t" >/dev/null && echo "RESULT box_$k=https :$p -> 127.0.0.1:$t"; fi
  done
fi

h=""; for _ in $(seq 1 30); do h=$(curl -fs -m 3 http://127.0.0.1:$APP_PORT/healthz || true); [ -n "$h" ] && break; sleep 1; done
echo "RESULT healthz=$(printf '%s' "$h" | jq -c '{ok, revision}' 2>/dev/null || echo none) port=$APP_PORT"

# ---------- the vault's keys, shown ONCE (v3 M2, m0-baseline gap 7): a vault this install made (ops/openbao/bootstrap.sh keys-pending) has a recovery key and a static seal key
# that exist only on this machine. Both go to the terminal (not the log) in one marked block at the end of the run that made them, for the operator to store off the machine; the next run does
# not show them again. Shown here, not kept for a page: no process but root ever holds them (M6's first-run page can link to this step, never show the keys). Production only. ----------
if [ -z "$N" ] && [ -f "$BAO_ROOT/keys-pending" ]; then
  rk=$(jq -r '.recovery_keys_b64[0] // empty' "$BAO_ROOT/init.json" 2>/dev/null || true); sk=$(systemd-creds decrypt --name=static-key "$CRED" - 2>/dev/null | base64 -w0 || true)
  if [ -n "$rk" ] && [ -n "$sk" ]; then
    rk=$rk sk=$sk BAO_ROOT=$BAO_ROOT CRED=$CRED bash "$R/ops/install-keys.sh" >&3   # the terminal only (fd 3), never the tee: the 0600 log must not hold the keys
    unset rk sk; date -u +%FT%TZ > "$BAO_ROOT/keys-shown"; rm -f "$BAO_ROOT/keys-pending"; echo "RESULT keys=shown once (above)"
  else echo "RESULT keys=NOT shown: the recovery key ($BAO_ROOT/init.json) or the seal key ($CRED) could not be read; the next run tries again"; fi
elif [ -z "$N" ] && [ -f "$BAO_ROOT/keys-shown" ]; then echo "RESULT keys=shown at $(cat "$BAO_ROOT/keys-shown") (not again)"; fi

# ---------- the test tool server (design v3 M4 §9): a test install only, production never. ci/fake/testmcp.py on 127.0.0.1:8314 (ops/units/ao-testmcp.service), bearer
# "testtoken": the acceptance adds it as a tool server (step 11) and answers a project's slot with it (step 6), so readiness's tools/list gets an answer. ----------
if [ "$TEST_MODULES" = yes ] && [ -z "$N" ]; then
  dpkg -s python3 >/dev/null 2>&1 || apt-get install -y python3-minimal </dev/null >/dev/null
  install -d -o root -g root -m 0755 /usr/local/lib/paranoia; tm=no
  install -o root -g root -m 0644 "$R/ci/fake/testmcp.py" /usr/local/lib/paranoia/testmcp.py.new; put_new /usr/local/lib/paranoia/testmcp.py 0644 && tm=yes
  cp "$R/ops/units/ao-testmcp.service" /etc/systemd/system/ao-testmcp.service.new; if put_new /etc/systemd/system/ao-testmcp.service 0644; then systemctl daemon-reload; tm=yes; fi
  systemctl enable ao-testmcp.service >/dev/null 2>&1
  if [ $tm = yes ] || ! systemctl is-active --quiet ao-testmcp.service; then systemctl restart ao-testmcp.service; fi
  ok=""; for i in $(seq 1 20); do
    grep -q '"echo"' < <(curl -fsS -m 3 -H 'Authorization: Bearer testtoken' -H 'Content-Type: application/json' -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' http://127.0.0.1:8314/mcp 2>/dev/null) && { ok=yes; break; }; sleep 1
  done
  [ -n "$ok" ] && echo "RESULT test_tool_server=http://127.0.0.1:8314/mcp (answers tools/list; bearer testtoken)" || { echo "RESULT test_tool_server=FAILED: ao-testmcp.service does not answer tools/list on 127.0.0.1:8314"; exit 1; }
fi

# ---------- the acceptance's Forgejo fixtures (design v3 M3 PR 5, PR 7): a test install with the bundled Forgejo only. The bot's repositories paranoia-bot/acceptance-app (a
# project picks it) and paranoia-bot/acceptance-skills with a token that reads it (ops/forgejo/acceptance-fixture.sh); the acceptance adds both in the GUI. Production never
# passes --test-modules. ----------
if [ "$TEST_MODULES" = yes ] && [ -z "$N" ] && [ "$FORGEJO" = yes ] && [ -x /usr/local/bin/forgejo ]; then bash "$R/ops/forgejo/acceptance-fixture.sh" "$R/ci/acceptance/fixtures/skill-source" "$ETC/acceptance"
elif [ "$TEST_MODULES" = yes ]; then echo "RESULT skills_fixture=none (no bundled Forgejo on this install: the acceptance's code-host and skill-source steps record it)"; fi

# ---------- the way in, last. The ONE URL the owner reads is access_url, the run's last RESULT line: on a fresh install it carries a one-time token (24 hours, spent by the first-run
# page that creates the owner account; ao admin first-run-token). With an owner already there (a re-run, a restore) it is the plain address and no token is made.
# access_url is printed only when every step before it passed (set -e): the acceptance asserts it (ci/acceptance/first-run.js step 15). The CLI path (ao admin set-password) stays for recovery. ----------
case $ACCESS:${SERVE_PORT:-} in
  tailscale:?*) url=https://$TS_HOST:$SERVE_PORT/; how="on the tailnet";;
  tailscale:)   url=http://$(tailscale ip -4 2>/dev/null | head -n 1):$APP_PORT/; how="on the tailnet";;
  *)            url=http://127.0.0.1:$APP_PORT/; how="through an SSH tunnel: ssh -L $APP_PORT:127.0.0.1:$APP_PORT <you>@$(hostname -f 2>/dev/null || hostname), then open it";;
esac
first_run() { # sets $url to the first-run URL when no owner exists yet; the token appears only in the access_url line, so in the console and in the 0600 root log, nowhere else
  local tok rc=0
  tok=$(sudo -u "$APP_U" -H env "$(sudo grep ^AO_DSN= "$ETC/app.env")" "$APP_HOME/bin/ao" admin first-run-token) || rc=$?
  case $rc in
    0) url="${url}first-run?token=$tok"; echo "RESULT first_run=open the access_url below to create the owner account (the link works once, for 24 hours)";;
    3) echo "RESULT first_run=an owner account exists: sign in at the access_url below (if the password is lost: ao admin set-password owner, on this machine)";;
    *) echo "install: the first-run link could not be made (exit $rc)" >&2; return 1;;
  esac
}
first_run
# the box images (ops/deploy.sh builds them): a box without them runs no card of a project with code, so the install says so in its result, in words (access_url stays the last line)
if [ -x $APP_HOME/bin/ao ]; then
  bi=$(cd $APP_HOME && sudo -u $APP_U -H env XDG_RUNTIME_DIR=/run/user/$(id -u $APP_U) $APP_HOME/bin/ao box-images status 2>&1) && echo "RESULT box_images=ready" \
    || echo "RESULT box_images=$(grep -m1 '^not ready:' <<<"$bi" || echo "not ready: the box images cannot be read: $(tail -n1 <<<"$bi")")"
fi
echo "RESULT install_secs=$(($(date +%s) - T0))"
echo "install: the link below opens Paranoia $how"   # prose has its own line: a RESULT line holds only its value, so a script that takes everything after = gets the URL
echo "RESULT access_url=$url"
