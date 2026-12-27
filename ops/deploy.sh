#!/usr/bin/env bash
# Deploy, as root on the box, from a release (ops/release.sh: root's own copy and build of a commit, /usr/local/lib/paranoia/<commit>/; this script's own tree is that release).
# Order (R37, R42): every step that can fail before the app runs the new code (the image pulls, migrate, the export role, the seeds, the imports, skills, seccomp) runs the release's OWN
# bin/ao on the release's own seed tree. Everything the install runs is one version directory (ops/versions.sh): programs, scripts, seed, harness trees, connectors, settings files and
# units are laid out whole before the first change, and the one link to the version in use is switched after the database is prepared, then the restart. So a failed step, a stop signal
# or a killed update ends on the previous version (versions.sh go_back, ops/settle.sh). Nothing is taken from the CI user's tree (LLD 3.2). The broker is its own binary (cmd/ao-broker, R38).
# AO_INST names the install (ops/instance.sh; empty = production, its paths as always).
# Last, the health check (LLD 5.1 step 5, 5.2): /healthz is polled for up to 60 s, then the egress proxy must serve this release's helper. Healthy: root records the revision, which is what "deployed" means (ops/instance.sh deployed).
# Root writes nothing below the app's home: what goes there is written by the app's account (ops/instance.sh as_app).
# A failed check puts the previous version back by itself; after a migration the previous binary cannot read it also restores the database from this update's backup, by itself
# (owner ruling 2026-11-14: no failure waits for a person). Either way it exits 1.
# Exit 3: stopped before anything was changed (a refusal, or a step before the egress proxy and migrate); exit 4: the new revision runs and is healthy, but its proxy check failed (no rollback).
# AO_CONFIG_IMPORT: directories of owner-config files (`ao config export`), ':'-separated, imported after migrate and the seed's install phase and before the seed (R10, R29 a: import
# only adds, the seed only adds, so the owner's versions are loaded first, onto this box's own servers); ops/install.sh passes the restored config and then the bootstrap settings it
# writes once (R9).
# AO_CONFIG_DIR (optional): the box's read-only checkout of the owner's config repository (as ci/box/run.sh takes it); its connectors/ are installed beside Paranoia's own (ops/install-connectors.sh).
# Without it only Paranoia's own are installed, and the owner's installed before are left as they are.
# Every ending after the lock says what was found (ops/outcome.sh): printed, and for production written to the status file the Update Paranoia page reads.
set -euo pipefail
R=$(cd "$(dirname "$0")/.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"; umask 022
# production takes only a release of main (ops/instance.sh MAIN_ONLY, ops/main-only.sh): refused in words before the backup and before anything is changed. An instance install
# (AO_INST, the name ops/instance.sh gives every path of; it refuses a production name) is the throwaway path and takes any release.
[ -z "$MAIN_ONLY" ] || { . "$R/ops/main-only.sh"; main_release_or_refuse "$R" deploy || exit 3; }
# one deploy at a time on the box (ops/autodeploy.sh holds the same lock for its tick and passes PARANOIA_DEPLOY_LOCKED); a second one waits, then refuses
if [ -z "${PARANOIA_DEPLOY_LOCKED:-}" ]; then LD=${AO_DEPLOY_TEST_LOCKDIR:-/run/paranoia}; install -d -m 0755 "$LD"; exec 8>"$LD/deploy.lock"   # AO_DEPLOY_TEST_LOCKDIR: ci/harness-proof/P0h, which runs as the CI user
  flock -n 8 || { echo "deploy: another deploy runs; waiting for it (up to 30 min)"; flock -w 1800 8 || { echo "deploy: REFUSED: another deploy still runs.$([ -n "${PARANOIA_DEPLOY_REPLACED:-}" ] || echo ' Nothing was changed.')"; exit 3; }; }; fi
. "$R/ops/outcome.sh"; . "$R/ops/versions.sh"
# from here to the end no command this script runs inherits the lock's descriptor (bash keeps it, close-on-exec): a child that outlives a killed deploy does not keep the next one out
{
E= V= MIG=
# once the mark is written, every ending but the healthy one puts the previous version back (ops/versions.sh go_back); before the migration started there is nothing but the
# mark and the new version to drop
on_exit() { local rc=$?; set +e; trap - EXIT; trap '' TERM INT HUP PIPE
  if mark_mine; then
    if [ -z "$MIG" ]; then rm -f "$MARK"; rm -rf "$V"
    else [ "$rc" != 0 ] || rc=1; go_back; fi
  elif [ -z "$CHANGED" ] && [ -n "$V" ] && [ "$(cur_name)" != "${V##*/}" ]; then rm -rf "$V"
  fi
  [ -z "$V" ] || rm -f "$MARK.new"
  outcome_end "$rc"; [ -z "$E" ] || rm -rf "$E"; exit "$END_RC"; }
trap on_exit EXIT; trap 'exit 143' TERM; trap 'exit 130' INT; trap 'exit 129' HUP
rev=$(cat "$R/REVISION" 2>/dev/null || true)
record_or_refuse deploy >/dev/null || { refuse "$RECORD_REFUSAL"; exit 3; }
prevrev=$(deployed_rev)
# an update that stopped without a last word is settled first: the backup below is then of a whole version
if [ -f "$MARK" ]; then
  echo "deploy: an earlier update did not finish: putting its previous version back first"
  bash "$R/ops/settle.sh" full 2>&1 || true
  [ ! -f "$MARK" ] || { refuse "an earlier update did not finish and its previous version could not be put back (above). Fix that cause, then: bash $LIVE/settle.sh full"; exit 3; }
  prevrev=$(deployed_rev)
fi
# the running version is kept whole and gone back to under the commit on record: a record that does not name what answers would label it wrongly (the record stays the authority;
# nothing answering says nothing)
if [ -n "$prevrev" ] && deployed; then
  answers=$(curl -s -m 2 "http://127.0.0.1:$APP_PORT/healthz" | jq -r '.revision // empty' 2>/dev/null || true)
  if [[ $answers =~ ^[0-9a-f]{40}$ && $answers != "$prevrev" ]]; then
    # an update killed between its mark's removal and its record: the current version, root's own, says it is the one that answers
    [ "$(head -c 40 "$CUR/REVISION" 2>/dev/null)" = "$answers" ] || { refuse "the record of what runs ($STATE/deployed.$APP_U) names $prevrev, but revision $answers answers. Put the record right and deploy again: echo $answers | sudo tee $STATE/deployed.$APP_U"; exit 3; }
    record_deployed "$answers"; prevrev=$answers; echo "deploy: the record of what runs named another revision than the current version, which answers: it now names $answers"
  fi
fi
# the first step, before anything is changed: the backup (ops/backup.sh). If it refuses or fails, the deploy stops here with nothing changed. There is no way to skip it.
bout=$(bash "$(dirname "$0")/backup.sh" 2>&1) || { echo "$bout"; refuse "the backup refused or failed: $(stop_reason <<<"$bout")"; exit 3; }; echo "$bout"
dump=$(sed -n 's/^backup: \(.*\.dump\) [0-9]* bytes$/\1/p' <<<"$bout")   # this deploy's backup of the database (none on a first deploy)
# the real site's hosts are the owner's, held outside the repository: no run may ever reach them (design 6.3). Without the file the never list would be empty (slice-3 review, finding 3).
NEVER=$ETC/never-hosts
[ -f "$NEVER" ] || { refuse "$NEVER is missing. It lists the hosts no run may ever reach (the real site), one per line, # for comments; a file with only comments says there are none. The code holds no real name, so the owner creates it"; exit 3; }
[ -x "$R/bin/ao" ] && [ -x "$R/bin/ao-broker" ] || { refuse "$R/bin/ao or $R/bin/ao-broker missing: deploy from a release (ops/release.sh builds it)"; exit 3; }
# this install's env files, rendered whole (ops/instance.sh env_files) into a scratch dir: every ao command below runs with exactly what the app will run with; they replace the
# installed ones at the swap. One source for the database, ports and addresses (ops/instance.sh), not two. Until the switch the scripts are the new version's own.
E=$(mktemp -d); env_files "$E" || { refuse "the env files could not be rendered (above)"; exit 3; }
# the connector sources (Paranoia's connectors/, the owner's AO_CONFIG_DIR/connectors) must be root's and writable by no one else: checked here, before anything is changed, so an
# unsafe source stops the deploy in words with the install as it was (ops/install-connectors.sh --check; the install at the swap runs the same check again)
CONN_FROM=${AO_CONFIG_DIR:+$AO_CONFIG_DIR/connectors}
TESTMODS=; [ "$TEST_MODULES" != yes ] || TESTMODS=--with-test-modules   # a test install (AO_TEST_MODULES, ops/install.sh --test-modules) also gets the test modules; production never
bash "$R/ops/install-connectors.sh" --check $TESTMODS "$CONN_FROM" | sed 's/^/deploy: /' || { refuse "a connector source is not safe (above)"; exit 3; }
memory_release_or_refuse "$R" "$MEMORY" deploy >/dev/null || { refuse "$MEMORY_REFUSAL"; exit 3; }
mapfile -t AENV < <(grep -E '^[A-Z_]+=' "$E/app.env")
AO=$R/bin/ao   # the release's own binary, run as the app's user (the release is root-owned and world-readable)
aorun() { (cd $APP_HOME && sudo -u $APP_U -H env "${AENV[@]}" "$AO" "$@"); }
# the step image and the builder image (pkg/imagebuild: a build's network is held by the step image, the build runs in the builder, podman in a container) are pulled once, by the
# app's user, before any card needs them (a pull inside a transition could hang a card); recipes, logs, the build's base store and build contexts live in the builds directory
for img in "$IMG_ALPINE" "$IMG_BUILDER"; do sudo -u $APP_U -H env XDG_RUNTIME_DIR=/run/user/$(id -u $APP_U) bash -c "cd $APP_HOME && { podman image exists '$img' || podman pull -q '$img'; } >/dev/null" && echo "deploy: image $img present for $APP_U"; done
app_dirs 0700 $APP_HOME/builds || { refuse "$APP_HOME/builds could not be prepared: a link, or a folder of another owner, is in the way"; exit 3; }
# the switch writes links there: looked at now, before anything is changed
as_app sh -c '[ -d "$1" ] && [ ! -L "$1" ] && [ -O "$1" ]' sh "$APP_HOME/bin" || { refuse "$APP_HOME/bin is not a folder of $APP_U: a link, or a folder of another owner, is in the way"; exit 3; }
# ---------- the new version, whole (ops/versions.sh), before anything is changed ----------
[[ -z $prevrev || $prevrev =~ ^[0-9a-f]{40}$ ]] || { echo "deploy: the recorded revision is not a commit id: $prevrev"; exit 1; }
STEP="laying out the new version"
install -d -m 0755 "$LIVE" "$VERS"
# room for it, before anything is written: the release and the recorded harness trees, and as much again
need=$(du -skc "$R/bin" "$R/seed" "$R"/harness* "$APP_HOME/harness" 2>/dev/null | tail -n 1 | cut -f1 || true); need=$(( ${need:-0} * 2 + 51200 ))
free=$(df -Pk "$LIVE" | awk 'NR==2 {print $4}')
[ "${free:-0}" -ge "$need" ] || { refuse "too little disk space under $LIVE: $((free / 1024)) MB free, $((need / 1024)) MB needed"; exit 3; }
# the version that runs now becomes a whole one too, when it is not (an install from before whole versions, or an older release deployed over one)
if [ -n "$prevrev" ] && deployed && ! { on_layout && [ -f "$CUR/.complete" ]; }; then
  [ -f "$RELEASES/$prevrev/REVISION" ] || { refuse "the release that runs now is not at $RELEASES/$prevrev, and it is needed to keep that version whole: receive it again (ops/release-recv.sh)"; exit 3; }
  V=; ( ver_convert "$RELEASES/$prevrev" "$prevrev" ) || { refuse "the running version could not be laid out as a whole one (above)"; exit 3; }
  echo "deploy: the running version ${prevrev:0:7} is now $(cur_name)"
fi
old=$(cur_name)
ver_new "$rev" || { refuse "no new version directory could be made under $VERS"; exit 3; }
vout=$( { ver_lay_out "$E" "$CONN_FROM" && ver_seal "$rev"; } 2>&1) || { sed 's/^/deploy: /' <<<"$vout"; refuse "the new version could not be laid out: $(stop_reason <<<"$vout")"; exit 3; }
[ -z "$vout" ] || sed 's/^\(deploy: \)\?/deploy: /' <<<"$vout"
sync
settle_unit || { refuse "the settle unit could not be written"; exit 3; }
AENV+=("AO_SKILLS_SCRIPT=$V/app/bin/skills.sh" "AO_GITSYNC_SCRIPT=$V/app/bin/gitsync.sh" "AO_CONFIG_SCRIPT=$V/app/bin/config-commit.sh")
v0=$(apg -c "select coalesce(max(version),0) from ao.schema_version" 2>/dev/null || echo 0)   # the schema before: what this deploy applies is above it
# the mark, before the first change (none on a first deploy: there is nothing to go back to)
if [ -n "$old" ] && deployed; then mark_write "$old" "${V##*/}" "$prevrev" "$rev" "$dump" "$v0" || { refuse "the update's mark could not be written"; exit 3; }; fi
# the egress proxy first (ops/squid/refresh.sh, the step install.sh runs; ci/gates/deploy-refreshes.sh), before migrate and the swap: a proxy that cannot be refreshed (an image that
# cannot be pulled, a container that does not run) stops the deploy HERE, with the old proxy running and nothing else changed, so no rollback or database restore is ever about the
# proxy. The new helper reads the lists the running app writes as well. Found 2026-12-16: the helper was install's alone, so production kept one that refused open egress.
STEP="refreshing the egress proxy"; mark_step "$STEP"
pout=$(bash "$R/ops/squid/refresh.sh" $APP_U $SQUID_PREFIX $INST_LABEL "$R" 2>&1) || { sed 's/^/deploy: squid: /' <<<"$pout"; refuse "the proxy step failed: $(stop_reason <<<"$pout")"; exit 3; }
sed 's/^/deploy: squid: /' <<<"$pout"
mark_step "migrating the database"; CHANGED=1 MIG=1 STEP="migrating the database"
aorun migrate
STEP="preparing the database (export role, seeds, config import, skills, images)"
# the export's read-only role after every migrate (R29 c): a config table a migration added gets its grant
bash "$R/ops/config-export-role.sh" | sed 's/^/deploy: /'
# R29 a, the order on a fresh database: the install phase (this box's own servers), then the owner's config laid on it (import), then the product's defaults (the seed). Each only
# adds, so on a database that has all three already nothing changes.
aorun seed --seed-dir $R/seed --install
# config (R10, R29 a): each directory is copied for the app's user, imported, and the copy removed; import only adds, so a second deploy changes nothing. The import also clones the
# skills an export names (skills.json, R23) through the release's skills script (AENV above).
IFS=: read -r -a imports <<<"${AO_CONFIG_IMPORT:-}"
for d in "${imports[@]}"; do
  [ -n "$d" ] || continue; [ -d "$d" ] || { echo "deploy: config directory $d is not there; nothing was imported from it"; exit 1; }
  c=$(mktemp -d); rsync -a --exclude .git "$d/" "$c/"; chown -R $APP_U:$APP_U "$c"; chmod 0700 "$c"
  aorun config import "$c"; rm -rf "$c"
done
# seed: idempotent. The harness is recorded at the swap, once its tree is in place (the row holds the tree's path and hash).
aorun seed --seed-dir $R/seed --never-hosts-file $NEVER
# skills (slice 4): the seed of the skills repository and of the lists in Config. Both are repeatable.
aorun skills seed --seed-dir $R/seed
app_dirs 0750 $APP_HOME/git
# the browser's seccomp profile (M5.5): generated from podman's default on this box, so a podman update shows in readiness as a stale profile until this runs again
app_dirs 0755 $APP_HOME/seccomp
aorun admin seccomp-browser
# the box images (images/tools/images.txt: the git helper's localhost/ao-tools-build:1 and the images of the system's environments) are built here, by the app's user, when one is
# missing or its recipe changed (`ao box-images build`, pkg/boximages: an image that is there and current is never rebuilt); --record gives the environments that name them the
# digests just built. A fresh install has none, and without the git helper no card of a project with code can run (journey 4.3). Not fatal: a box that cannot build them (no
# network to the Debian snapshot) still deploys; the Health page shows each image under Box images with a Build button, and a card that needs a missing one Blocks with a link there.
(cd $APP_HOME && timeout -k 10 1800 sudo -u $APP_U -H env "${AENV[@]}" XDG_RUNTIME_DIR=/run/user/$(id -u $APP_U) "$AO" box-images build --record) 2>&1 | sed 's/^/deploy: /' \
  || echo "deploy: the box images are not all built (above): Health, Box images, Build builds them; cards that need them Block until then"
# ---------- the harness records ----------
# the trees are in the new version already. A release that carries harness trees (ops/release-build.sh, v3 M3 §4.6: harness-trees/<name>/<version>/ and PROOFS.json, checked against
# harness-trees/SHA256SUMS by release-recv) has each recorded and made current by `ao harness install --proof`: proven only when the release's CI proved exactly these bytes.
# CONTRACT_OK counts for nothing there; nothing is proven without a proof. --current makes a tree current only when it is proven: an unproven tree never takes the mark from the
# proven version a run uses (it says which version it kept current).
# A release without them (a source release: ops/autodeploy.sh, ops/release.sh) is as before: the seed records harness/fake, usable only when its contract test passed for this tree
# (CONTRACT_OK=1, set by the box's script after its CI ran ci/harness-contract).
STEP="recording the harness trees"; mark_step "$STEP"
mine=" "
if [ -f "$R/harness-trees/PROOFS.json" ]; then
  for d in "$R"/harness-trees/*/*/; do d=${d%/}; v=${d##*/}; n=${d%/*}; n=${n##*/}; mine="$mine$n/$v "
    aorun harness install $V/app/harness/$n/$v --proof "$R/harness-trees/PROOFS.json" --current | sed 's/^/deploy: /'
  done
else
  aorun seed --seed-dir $R/seed --harness-dir $V/app/harness-release/fake --never-hosts-file $NEVER ${CONTRACT_OK:+--contract-ok}
  mine=" fake/$(jq -r '.version // empty' "$V/app/harness-release/fake/manifest.json" 2>/dev/null || true) "
fi
# the trees that came along from earlier versions are the same bytes: their rows name them here
if [ -n "$(pgsu "select 1 from pg_tables where schemaname='ao' and tablename='harness_versions'" -d $DB)" ]; then
  for d in "$V"/app/harness/*/*/; do d=${d%/}; [ -d "$d" ] || continue; v=${d##*/}; n=${d%/*}; n=${n##*/}
    [[ $mine == *" $n/$v "* ]] || harness_repoint "$d"
  done
fi
STEP="preparing the connectors"
install -d -o $BRK_U -g $BRK_U -m 0700 $BRK_HOME/connector-work
STEP="applying the vault layout"; mark_step "$STEP"
# the vault's policies follow the release (ops/openbao/layout.sh, idempotent; install.sh runs it too): a release that needs a new capability (a project's delete) has it before it runs
bash "$R/ops/openbao/layout.sh" | sed 's/^/deploy: bao layout: /'
STEP="updating the memory service"; mark_step "$STEP"
# and the memory service follows the release's pin (ops/memory/install.sh, idempotent: it restarts hms only when its binary changed). Found at Task 3: a release with a new hms
# (the purge tool) was deployed while the old hms ran on. A failed health check does not put the previous hms back; hms keeps its tools backward compatible.
if [ "$MEMORY" = yes ]; then bash "$R/ops/memory/install.sh" | sed 's/^/deploy: memory: /'; else echo "deploy: memory: not connected (AO_MEMORY, ops/instance.sh)"; fi
# ---------- the switch: the new version becomes the current one by one rename, then its units, then the restart ----------
STEP="switching to the new version"; mark_step "$STEP"
MIXED=1
ver_switch "${V##*/}"
link_paths
STEP="writing the system units"; mark_step "$STEP"
# the app's and the broker's system units, as the new version holds them
ver_units "$CUR"
# production's deploy of main (ops/autodeploy.sh): its units follow the release like the app's. The owner starts it from Settings → Update Paranoia (the app rewrites
# $APP_HOME/run/deploy/request, root's paranoia-deploy-now.path sees it; the status goes to root's /var/lib/paranoia/deploy). The timer is installed, never enabled here.
DN=paranoia-autodeploy.service:paranoia-autodeploy.timer:paranoia-deploy-now.service:paranoia-deploy-now.path
[ -z "$MAIN_ONLY" ] || for u in ${DN//:/ }; do if put_unit "$R/ops/units/$u" $u; then echo "deploy: /etc/systemd/system/$u rendered anew"; fi; done
systemctl daemon-reload; systemctl enable $U_BRK.service $U_APP.service >/dev/null 2>&1
if [ -n "$MAIN_ONLY" ]; then
  systemctl disable --now paranoia-autodeploy.timer >/dev/null 2>&1 || true   # owner's order 2026-11-14: nothing deploys by itself
  install -d -m 0755 $STATE/deploy
  # the request directory: the page's requests to root (Update Paranoia; Connect harness-memory), where root's path unit listens. Update Paranoia needs a source as well, and the
  # app is told by the file "updates" in that directory, which the app user writes (root writes nothing into a directory the app owns). With the Forgejo read credential it is
  # empty; without one it holds the GitHub repository of the release (UPDATE_FROM), written below once this release is healthy. Root never reads it: ops/autodeploy.sh looks at
  # its own release.
  app_dirs 0755 $APP_HOME/run/deploy; systemctl enable --now paranoia-deploy-now.path >/dev/null 2>&1
  if [ -s /etc/credstore.encrypted/paranoia-forgejo-read.cred ]; then as_app cp /dev/null $APP_HOME/run/deploy/updates; echo "deploy: update button $(systemctl is-active paranoia-deploy-now.path)"
  elif [ -s "$R/UPDATE_FROM" ]; then echo "deploy: update button: from $(head -n 1 "$R/UPDATE_FROM"), once this release is healthy"
  else as_app rm -f $APP_HOME/run/deploy/updates; echo "deploy: update button waits for the read credential (ops/autodeploy-cred.sh < token); requests $(systemctl is-active paranoia-deploy-now.path)"; fi
fi
STEP="restarting"; mark_step "$STEP"
systemctl restart $U_APP.service && echo "deploy: restarted $U_APP.service"
# the broker restarts only when no run is live and no call confirmed with Do it is being done (a restart cuts every in-flight stream and tool call, design 2.3); otherwise it keeps the old binary until someone restarts it
live=$(apg -c "$LIVE_SQL" 2>/dev/null || echo 1)
if [ "$live" = 0 ] || ! systemctl is-active --quiet $U_BRK.service; then ! mark_mine || mark_set '.broker=true'; systemctl restart $U_BRK.service && echo "deploy: (re)started $U_BRK.service"
else echo "deploy: $U_BRK.service NOT restarted: $live live run(s) or confirmed call(s) would be cut. Restart it by hand when they are done."; fi
# memory (hms, M7.0): needs the broker with the memory address (AO_MEMORY_URL in the env files above; ops/memory/install.sh starts ao-hms.service; the broker reads it at start). The seed makes the shared, agent and project namespaces
# complete and imports the curated notes as active notes by the owner; it is repeatable and touches no project outside this product's `ao-` names. If the broker was not restarted (a run is live) it says so and does not fail the deploy.
# `systemctl restart` returns when the broker process has started, not when its admin socket exists: the seed waits for the socket (up to 30 s) instead of racing the broker's start.
for _ in $(seq 1 60); do [ -S $APP_HOME/run/admin/broker.sock ] && break; sleep 0.5; done
if [ "$MEMORY" = yes ] && ! aorun memory seed --seed-dir $R/seed; then
  echo "deploy: ao memory seed did NOT finish (the broker may still run its old binary: restart ao-broker when no run is live, then run it again)"
fi
# ---------- health (LLD 5.1 step 5, ops/versions.sh healthy) ----------
# a deploy by hand of production holds ops/autodeploy.sh until main moves (a rollback is not undone by the next tick)
held() { [ -n "$MAIN_ONLY" ] && [ -z "${PARANOIA_AUTODEPLOY:-}" ] || return 0; install -d -m 0700 $STATE/autodeploy
  printf '%s %s\n' "$1" "$(git -C $STATE/src/agent-orchestrator.git rev-parse -q --verify refs/heads/main 2>/dev/null || true)" > $STATE/autodeploy/hold; }   # with main's tip as root's mirror last saw it
# the template environment's image on the runtime stack (design v3 M4 §7): queued once the new binary is healthy, never waited for, so the install's time does not grow; the app's
# own loop finishes the build (a transient unit) and the Health page shows it. `ao image template-build` checks the template's image (one walled start, at most 2 minutes) and
# queues only when it lacks what a harness needs (a fresh install's alpine). It is bounded: a command that hangs is killed at 5 minutes and the deploy goes on, ok.
template_image() { (cd $APP_HOME && timeout -k 10 300 sudo -u $APP_U -H env "${AENV[@]}" XDG_RUNTIME_DIR=/run/user/$(id -u $APP_U) $CUR/app/bin/ao image template-build) 2>&1 | sed 's/^/deploy: /' || true; }
# a release may ask one more right of a code host's bot token (read:issue, PAR-207): the bundled bot's token is renewed (ops/forgejo/bot.sh --renew), and of a host whose token
# still lacks one the update says so in one sentence. Never the deploy's ending: the app is healthy.
code_hosts() {
  local renew=0 rc=0 out names
  if [ -z "$N" ] && [ "$PROFILE" = product ] && [ "${FORGEJO:-no}" = yes ]; then timeout -k 10 300 bash "$R/ops/forgejo/bot.sh" --renew 2>&1 | sed 's/^forgejo-bot: /deploy: /' || renew=$?; fi
  out=$(cd $APP_HOME && timeout -k 10 120 sudo -u $APP_U -H env "${AENV[@]}" $CUR/app/bin/ao codehost check 2>&1) || rc=$?
  [ -z "$out" ] || sed 's/^/deploy: code host check: /' <<<"$out"
  names=$(sed -n 's/^lacks \([^ ]*\):.*/\1/p' <<<"$out" | paste -sd, | sed 's/,/, /g')
  if [ -n "$names" ]; then note "The bot token of code host $names may not read CI logs (read:issue): set a new one under Integrations, Code hosts, the host's card, Change the bot token."
  elif [ $renew != 0 ] && [ $renew != 2 ]; then note "The new bot token of code host forgejo could not be made or confirmed: look at it under Integrations, Code hosts."
  else case $rc in 0|3|4|5) ;; *) note "The update could not check whether the code hosts' bot tokens may read CI logs: look under Integrations, Code hosts.";; esac; fi
}
# and the egress proxy still serves this release's helper and squid.conf, attached to every run network (what the RUNNING proxy reads, not only the files). It was refreshed
# before migrate; one that fails this check now does not roll the app back (the app is healthy and a rollback repairs no proxy): the deploy fails in words and the next one refreshes it
proxy_serves() { bash "$R/ops/squid/refresh.sh" $APP_U $SQUID_PREFIX $INST_LABEL "$R" --check 2>&1 | sed 's/^/deploy: /'; }
STEP="checking the health of the new release"; mark_step "$STEP"
if ! healthy "$rev"; then
  mark_mine || DONE_WORDS="Nothing was put back: no version ran here before that passed a health check."
  exit 1
fi
# the update is over: from here on nothing is put back
rm -f "$MARK"; DONE_WORDS="The new version runs and is healthy; nothing was put back."
record_deployed "$rev"; held "$rev"
if [ -n "$MAIN_ONLY" ] && [ ! -s /etc/credstore.encrypted/paranoia-forgejo-read.cred ] && [ -s "$R/UPDATE_FROM" ]; then
  as_app tee $APP_HOME/run/deploy/updates < "$R/UPDATE_FROM" >/dev/null || note "the Update page could not be told where this install updates from"
fi
if [ "$MEMORY" = yes ] && [ -n "${PARANOIA_MEMORY:-}" ]; then
  install -d -m 0755 "$ETC"; { grep -v '^AO_MEMORY=' "$MARKER" 2>/dev/null || true; echo AO_MEMORY=yes; } > "$MARKER.new"; mv -f "$MARKER.new" "$MARKER"
fi
template_image; code_hosts
STEP="updating the other parts (notifications, watchdog, CI units, backup, box check)"
# the other parts ops/install.sh puts on the box follow the release too, each by the step install.sh runs, idempotent, restarting only what changed: ntfy, the watchdog, the CI
# user's units, and on the dev box the CI runner's own proxy (ops/forgejo/runner.sh makes it under the user ci in /etc/forgejo-runner/squid; it reads the same helper). A step that
# fails does not stop the swap half way: it is said, and named in the deploy's status (note).
for s in install-ntfy install-watchdog install-ci-units install-backup install-boxcheck; do bash "$R/ops/$s.sh" 2>&1 | sed "s/^/deploy: $s: /" || note "ops/$s.sh did not finish: that part keeps its previous release"; done
if [ -n "$CI_USER" ] && [ -d /etc/forgejo-runner/squid ] && id ci >/dev/null 2>&1; then
  SQUID_DIR=/etc/forgejo-runner/squid SQUID_OWNER=root bash "$R/ops/squid/refresh.sh" ci ci ci "$R" 2>&1 | sed 's/^/deploy: ci proxy: /' || note "the CI runner's proxy could not be refreshed: it keeps its previous helper"
fi
ver_clean
proxy_serves || { note "the egress proxy does not serve its release; no rollback: the next deploy refreshes it"; exit 4; }
echo "deploy: ok revision $rev"; exit 0
} 8>&-
