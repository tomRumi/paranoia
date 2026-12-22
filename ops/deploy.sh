#!/usr/bin/env bash
# Deploy, as root on the box, from a release (ops/release.sh: root's own copy and build of a commit, /usr/local/lib/paranoia/<commit>/; this script's own tree is that release).
# Order (R37, R42): every step that can fail before the app runs the new code (the image pulls, migrate, the export role, the seeds, the imports, skills, seccomp) runs the release's OWN
# bin/ao on the release's own seed tree and skills script, so a failed step leaves the running install as it was: its binaries, units, env files, trees, scripts and REVISION. Only then
# the swap: the harness and seed trees, the scripts and connectors, bin/ao to ao_app (app), bin/ao-broker to ao_broker's root-owned dir, the env files (ops/instance.sh env_files,
# rendered whole), the app's and the broker's units (each with the binary it runs), then the restart. Nothing is taken from the CI user's tree (LLD 3.2). The broker is its own binary (cmd/ao-broker, R38).
# The binaries it replaces are kept as ao.prev and ao-broker.prev when the install has had a healthy deploy. AO_INST names the install (ops/instance.sh; empty = production, its paths as always).
# Last, the health check (LLD 5.1 step 5, 5.2): /healthz is polled for up to 60 s, then the egress proxy must serve this release's helper. Healthy: $APP_HOME/REVISION is written, which is what "deployed" means (ops/instance.sh deployed).
# A failed check rolls the binaries back by itself when the deploy applied only additive migrations (the old binary reads that schema); after a breaking one it also restores the
# database from this deploy's backup, by itself (owner ruling 2026-11-14: no failure waits for a person). Either way it exits 1.
# Exit 3: stopped before anything was changed (the proxy step, before migrate); exit 4: the new revision runs and is healthy, but its proxy check failed (no rollback).
# AO_CONFIG_IMPORT: directories of vps_config files (`ao config export`), ':'-separated, imported after migrate and the seed's install phase and before the seed (R10, R29 a: import
# only adds, the seed only adds, so the owner's versions are loaded first, onto this box's own servers); ops/install.sh passes the restored config and then the bootstrap settings it
# writes once (R9).
# AO_CONFIG_DIR (optional): the box's read-only checkout of the owner's vps_config (as ci/box/run.sh takes it); its connectors/ are installed beside Paranoia's own (ops/install-connectors.sh).
# Without it only Paranoia's own are installed, and the owner's installed before are left as they are.
set -euo pipefail
R=$(cd "$(dirname "$0")/.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"; APP=$APP_HOME/bin; BRK=$BRK_HOME/bin
# production takes only a release of main (ops/instance.sh MAIN_ONLY, ops/main-only.sh): refused in words before the backup and before anything is changed. An instance install
# (AO_INST, the name ops/instance.sh gives every path of; it refuses a production name) is the throwaway path and takes any release.
[ -z "$MAIN_ONLY" ] || { . "$R/ops/main-only.sh"; main_release_or_refuse "$R" deploy || exit 1; }
# one deploy at a time on the box (ops/autodeploy.sh holds the same lock for its tick and passes PARANOIA_DEPLOY_LOCKED); a second one waits, then refuses
if [ -z "${PARANOIA_DEPLOY_LOCKED:-}" ]; then LD=${AO_DEPLOY_TEST_LOCKDIR:-/run/paranoia}; install -d -m 0755 "$LD"; exec 8>"$LD/deploy.lock"   # AO_DEPLOY_TEST_LOCKDIR: ci/harness-proof/P0h, which runs as the CI user
  flock -n 8 || { echo "deploy: another deploy runs; waiting for it (up to 30 min)"; flock -w 1800 8 || { echo "deploy: REFUSED: another deploy still runs. Nothing was changed."; exit 1; }; }; fi
# the first step after that, before anything is read or changed: the backup (ops/backup.sh). If it refuses or fails, the deploy stops here with nothing changed. There is no way to skip it.
# note <text>: said, and kept for the deploy's status (ops/autodeploy.sh passes PARANOIA_DEPLOY_NOTES and shows the notes on the Update Paranoia page)
note() { echo "deploy: $*"; [ -z "${PARANOIA_DEPLOY_NOTES:-}" ] || echo "$*" >> "$PARANOIA_DEPLOY_NOTES"; }
# stop_reason: the last line a failed step said (stdin), without bash's "<file>: line N:" prefix: the reason the page shows
stop_reason() { grep -v '^RESULT ' | sed '/^$/d' | tail -n 1 | sed -E 's/^[^ :]+: line [0-9]+: //; s/^squid: //'; }
bout=$(bash "$(dirname "$0")/backup.sh") || { echo "$bout"; exit 1; }; echo "$bout"
dump=$(sed -n 's/^backup: \(.*\.dump\) [0-9]* bytes$/\1/p' <<<"$bout")   # this deploy's backup of the database (none on a first deploy)
# the real site's hosts are the owner's, held outside the repository: no run may ever reach them (design 6.3). Without the file the never list would be empty (slice-3 review, finding 3).
NEVER=$ETC/never-hosts
[ -f "$NEVER" ] || { echo "deploy: $NEVER is missing. It lists the hosts no run may ever reach (the real site), one per line, # for comments; a file with only comments says there are none. The code holds no real name, so the owner creates it. Nothing was deployed."; exit 1; }
[ -x "$R/bin/ao" ] && [ -x "$R/bin/ao-broker" ] || { echo "deploy: $R/bin/ao or $R/bin/ao-broker missing: deploy from a release (ops/release.sh builds it)"; exit 1; }
# this install's env files, rendered whole (ops/instance.sh env_files) into a scratch dir: every ao command below runs with exactly what the app will run with; they replace the
# installed ones at the swap. One source for the database, ports and addresses (ops/instance.sh), not two. Until the swap the skills script is the release's own copy.
E=$(mktemp -d); trap 'rm -rf "$E"' EXIT; env_files "$E" || exit 1
# the connector sources (Paranoia's connectors/, the owner's AO_CONFIG_DIR/connectors) must be root's and writable by no one else: checked here, before anything is changed, so an
# unsafe source stops the deploy in words with the install as it was (ops/install-connectors.sh --check; the install at the swap runs the same check again)
CONN_FROM=${AO_CONFIG_DIR:+$AO_CONFIG_DIR/connectors}
TESTMODS=; [ "$TEST_MODULES" != yes ] || TESTMODS=--with-test-modules   # a test install (AO_TEST_MODULES, ops/install.sh --test-modules) also gets the test modules; production never
bash "$R/ops/install-connectors.sh" --check $TESTMODS "$CONN_FROM" | sed 's/^/deploy: /' || { echo "deploy: a connector source is not safe (above); nothing was deployed"; exit 1; }
mapfile -t AENV < <(grep -E '^[A-Z_]+=' "$E/app.env"); AENV+=("AO_SKILLS_SCRIPT=$R/ops/skills/skills.sh")
ae() { sed -n "s/^$1=//p" "$E/app.env"; }
AO=$R/bin/ao   # the release's own binary, run as the app's user (the release is root-owned and world-readable)
aorun() { (cd $APP_HOME && sudo -u $APP_U -H env "${AENV[@]}" "$AO" "$@"); }
# the step image and the builder image (pkg/imagebuild: a build's network is held by the step image, the build runs in the builder, podman in a container) are pulled once, by the
# app's user, before any card needs them (a pull inside a transition could hang a card); recipes, logs, the build's base store and build contexts live in the builds directory
for img in "$IMG_ALPINE" "$IMG_BUILDER"; do sudo -u $APP_U -H env XDG_RUNTIME_DIR=/run/user/$(id -u $APP_U) bash -c "cd $APP_HOME && { podman image exists '$img' || podman pull -q '$img'; } >/dev/null" && echo "deploy: image $img present for $APP_U"; done
install -d -o $APP_U -g $APP_U -m 0700 $APP_HOME/builds
# the egress proxy first (ops/squid/refresh.sh, the step install.sh runs; ci/gates/deploy-refreshes.sh), before migrate and the swap: a proxy that cannot be refreshed (an image that
# cannot be pulled, a container that does not run) stops the deploy HERE, with the old proxy running and nothing else changed, so no rollback or database restore is ever about the
# proxy. The new helper reads the lists the running app writes as well. Found 2026-12-16: the helper was install's alone, so production kept one that refused open egress.
pout=$(bash "$R/ops/squid/refresh.sh" $APP_U $SQUID_PREFIX $INST_LABEL "$R" 2>&1) || { sed 's/^/deploy: squid: /' <<<"$pout"; note "nothing was deployed; the proxy step failed: $(stop_reason <<<"$pout")"; exit 3; }
sed 's/^/deploy: squid: /' <<<"$pout"
v0=$(pgsu "select coalesce(max(version),0) from ao.schema_version" -d $DB 2>/dev/null || echo 0)   # the schema before: what this deploy applies is above it
aorun migrate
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
install -d -o $APP_U -g $APP_U -m 0750 $APP_HOME/git
# the browser's seccomp profile (M5.5): generated from podman's default on this box, so a podman update shows in readiness as a stale profile until this runs again
install -d -o $APP_U -g $APP_U -m 0755 $APP_HOME/seccomp
aorun admin seccomp-browser
# the box images (images/tools/images.txt: the git helper's localhost/ao-tools-build:1 and the images of the system's environments) are built here, by the app's user, when one is
# missing or its recipe changed (`ao box-images build`, pkg/boximages: an image that is there and current is never rebuilt); --record gives the environments that name them the
# digests just built. A fresh install has none, and without the git helper no card of a project with code can run (journey 4.3). Not fatal: a box that cannot build them (no
# network to the Debian snapshot) still deploys; the Health page shows each image under Box images with a Build button, and a card that needs a missing one Blocks with a link there.
(cd $APP_HOME && timeout -k 10 1800 sudo -u $APP_U -H env "${AENV[@]}" XDG_RUNTIME_DIR=/run/user/$(id -u $APP_U) "$AO" box-images build --record) 2>&1 | sed 's/^/deploy: /' \
  || echo "deploy: the box images are not all built (above): Health, Box images, Build builds them; cards that need them Block until then"
# ---------- the swap, just before the restart ----------
# the harness and seed trees of this revision, in the app's own directories (the app reads nothing from the release or the build user's tree).
# A release that carries harness trees (ops/release-build.sh, v3 M3 §4.6: harness-trees/<name>/<version>/ and PROOFS.json, checked against harness-trees/SHA256SUMS by release-recv)
# gets each in $APP_HOME/harness/<name>/<version>/ with its modes kept (rsync -a; the owner becomes the app's, which the tree hash does not cover), recorded and made current by
# `ao harness install --proof`: proven only when the release's CI proved exactly these bytes. CONTRACT_OK counts for nothing there; nothing is proven without a proof. --current
# makes a tree current only when it is proven: an unproven tree never takes the mark from the proven version a run uses (it says which version it kept current).
# A release without them (a source release: ops/autodeploy.sh, ops/release.sh) is as before: the seed records harness/fake, usable only when its contract test passed for this tree
# (CONTRACT_OK=1, set by the box's script after its CI ran ci/harness-contract).
install -d -o $APP_U -g $APP_U $APP_HOME/harness $APP_HOME/seed
rsync -a --delete "$R/seed/" $APP_HOME/seed/ && chown -R $APP_U:$APP_U $APP_HOME/seed
if [ -f "$R/harness-trees/PROOFS.json" ]; then
  # the seed's harness/fake of a release before trees (an M2 install) sat in $APP_HOME/harness/fake itself; its row moves to fake/<version>/, so the old files go
  rm -f $APP_HOME/harness/fake/run $APP_HOME/harness/fake/manifest.json
  for d in "$R"/harness-trees/*/*/; do d=${d%/}; v=${d##*/}; n=${d%/*}; n=${n##*/}
    install -d -o $APP_U -g $APP_U $APP_HOME/harness/$n
    rsync -a --delete "$d/" $APP_HOME/harness/$n/$v/ && chown -R $APP_U:$APP_U $APP_HOME/harness/$n/$v
    aorun harness install $APP_HOME/harness/$n/$v --proof "$R/harness-trees/PROOFS.json" --current | sed 's/^/deploy: /'
  done
else
  rsync -a --delete "$R/harness/fake/" $APP_HOME/harness/fake/ && chown -R $APP_U:$APP_U $APP_HOME/harness
  aorun seed --seed-dir $R/seed --harness-dir $APP_HOME/harness/fake --never-hosts-file $NEVER ${CONTRACT_OK:+--contract-ok}
fi
# the scripts the app runs: skills.sh owns skills.git; gitsync.sh moves work between agents through each project's bare repository (<AO_GIT_DIR>/<project>.git, slice 5, M5.3)
install -o $APP_U -g $APP_U -m 0755 "$R/ops/skills/skills.sh" $APP/skills.sh
install -o $APP_U -g $APP_U -m 0755 "$R/ops/git/gitsync.sh" $APP/gitsync.sh
# config-commit.sh commits the Settings page's export in the config repository the owner sets there (config_repo; unset in production, whose /srv/vps_config is root's)
install -o $APP_U -g $APP_U -m 0755 "$R/ops/config/commit.sh" $APP/config-commit.sh
# the projects' connectors (design 4.6, M6.1, R3): root-owned copies in the broker's connectors directory of Paranoia's own (connectors/: the code hosts) and the owner's (AO_CONFIG_DIR)
install -d -o $BRK_U -g $BRK_U -m 0700 $BRK_HOME/connector-work
bash "$R/ops/install-connectors.sh" $TESTMODS "$CONN_FROM" $BRK_HOME/connectors $BRK_U
# the way back: each binary that this deploy replaces is kept as <name>.prev (app_swap/brk_swap say it was), when the one it replaces passed a health check (deployed)
# record_deployed: what runs, as root's own record (/var/lib/paranoia/deployed, production and instances alike: one line per $APP_HOME), never the app's copy, which the app user can rewrite;
# the app's $APP_HOME/REVISION is written by the app user (root writes nothing into a directory the app owns)
record_deployed() { install -d -m 0755 /var/lib/paranoia; printf '%s\n' "$1" > /var/lib/paranoia/deployed.$APP_U.new && mv -f /var/lib/paranoia/deployed.$APP_U.new /var/lib/paranoia/deployed.$APP_U
  runuser -u $APP_U -- sh -c 'cat > "$1/REVISION.new" && mv -f "$1/REVISION.new" "$1/REVISION"' sh "$APP_HOME" < "$R/REVISION"; }
app_swap=0 brk_swap=0 prevrev=$(head -c 40 /var/lib/paranoia/deployed.$APP_U 2>/dev/null || head -c 40 $APP_HOME/REVISION 2>/dev/null || true)
[[ -z $prevrev || $prevrev =~ ^[0-9a-f]{40}$ ]] || { echo "deploy: the recorded revision is not a commit id: $prevrev"; exit 1; }
if deployed && [ -f $APP/ao ] && ! cmp -s $APP/ao "$AO"; then cp -p $APP/ao $APP/ao.prev; app_swap=1; fi
if deployed && [ -f $BRK/ao-broker ] && ! cmp -s $BRK/ao-broker "$R/bin/ao-broker"; then cp -p $BRK/ao-broker $BRK/ao-broker.prev; brk_swap=1; fi
install -o $APP_U -g $APP_U -m 0755 "$AO" $APP/ao.new && mv -f $APP/ao.new $APP/ao
for b in sockfwd; do [ -x "$R/bin/$b" ] && install -o $APP_U -g $APP_U -m 0755 "$R/bin/$b" $APP/$b || true; done
install -o root -g $BRK_U -m 0755 "$R/bin/ao-broker" $BRK/ao-broker.new && mv -f $BRK/ao-broker.new $BRK/ao-broker
for f in app.env broker.env; do cp "$E/$f" $ETC/$f.new; if put_new $ETC/$f 0644; then echo "deploy: $ETC/$f rendered anew"; fi; done
# the vault's policies follow the release (ops/openbao/layout.sh, idempotent; install.sh runs it too): a release that needs a new capability (a project's delete) has it before it runs
bash "$R/ops/openbao/layout.sh" | sed 's/^/deploy: bao layout: /'
# and the memory service follows the release's pin (ops/memory/install.sh, idempotent: it restarts hms only when its binary changed). Found at Task 3: a release with a new hms
# (the purge tool) was deployed while the old hms ran on. A failed health check does not put the previous hms back; hms keeps its tools backward compatible.
if [ "$MEMORY" = yes ]; then bash "$R/ops/memory/install.sh" | sed 's/^/deploy: memory: /'; else echo "deploy: memory: not connected (AO_MEMORY, ops/instance.sh)"; fi
# the other parts ops/install.sh puts on the box follow the release too, each by the step install.sh runs, idempotent, restarting only what changed: ntfy, the watchdog, the CI
# user's units, and on the dev box the CI runner's own proxy (ops/forgejo/runner.sh makes it under the user ci in /etc/forgejo-runner/squid; it reads the same helper). A step that
# fails does not stop the swap half way: it is said, and named in the deploy's status (note).
for s in install-ntfy install-watchdog install-ci-units install-backup install-boxcheck; do bash "$R/ops/$s.sh" 2>&1 | sed "s/^/deploy: $s: /" || note "ops/$s.sh did not finish: that part keeps its previous release"; done
if [ -n "$CI_USER" ] && [ -d /etc/forgejo-runner/squid ] && id ci >/dev/null 2>&1; then
  SQUID_DIR=/etc/forgejo-runner/squid SQUID_OWNER=root bash "$R/ops/squid/refresh.sh" ci ci ci "$R" 2>&1 | sed 's/^/deploy: ci proxy: /' || note "the CI runner's proxy could not be refreshed: it keeps its previous helper"
fi
# the app's and the broker's system units, rendered here with the binaries they run (a unit that names a binary not yet in place would loop on any restart); then the app restarts
for t in "ao-broker.service:$U_BRK" "ao.service:$U_APP"; do if put_unit "$R/ops/units/${t%%:*}" ${t#*:}.service; then echo "deploy: /etc/systemd/system/${t#*:}.service rendered anew"; fi; done
# production's deploy of main (ops/autodeploy.sh): its units follow the release like the app's. The owner starts it from Settings → Update Paranoia (the app rewrites
# $APP_HOME/run/deploy/request, root's paranoia-deploy-now.path sees it; the status goes to root's /var/lib/paranoia/deploy). The timer is installed, never enabled here.
DN=paranoia-autodeploy.service:paranoia-autodeploy.timer:paranoia-deploy-now.service:paranoia-deploy-now.path
[ -z "$MAIN_ONLY" ] || for u in ${DN//:/ }; do if put_unit "$R/ops/units/$u" $u; then echo "deploy: /etc/systemd/system/$u rendered anew"; fi; done
systemctl daemon-reload; systemctl enable $U_BRK.service $U_APP.service >/dev/null 2>&1
if [ -n "$MAIN_ONLY" ]; then
  systemctl disable --now paranoia-autodeploy.timer >/dev/null 2>&1 || true   # owner's order 2026-11-14: nothing deploys by itself
  install -d -m 0755 /var/lib/paranoia/deploy
  # the request directory: the page's requests to root (Update Paranoia; Connect harness-memory), where root's path unit listens. Update Paranoia needs the read credential as well:
  # the app is told by the file "updates" in that directory, which the app user writes (root writes nothing into a directory the app owns)
  install -d -o $APP_U -g $APP_U -m 0755 $APP_HOME/run/deploy; systemctl enable --now paranoia-deploy-now.path >/dev/null 2>&1
  if [ -s /etc/credstore.encrypted/paranoia-forgejo-read.cred ]; then runuser -u $APP_U -- touch $APP_HOME/run/deploy/updates; echo "deploy: update button $(systemctl is-active paranoia-deploy-now.path)"
  else runuser -u $APP_U -- rm -f $APP_HOME/run/deploy/updates; echo "deploy: update button waits for the read credential (ops/autodeploy-cred.sh < token); requests $(systemctl is-active paranoia-deploy-now.path)"; fi
fi
systemctl restart $U_APP.service && echo "deploy: restarted $U_APP.service"
# the broker restarts only when no run is live (a restart cuts every in-flight stream and tool call, design 2.3); otherwise it keeps the old binary until someone restarts it
live=$(sudo -u postgres psql -p $PG_PORT -d $DB -tAc "select count(*) from ao.runs where status in ('starting','running')" 2>/dev/null || echo 1)
if [ "$live" = 0 ] || ! systemctl is-active --quiet $U_BRK.service; then systemctl restart $U_BRK.service && brk_restarted=1 && echo "deploy: (re)started $U_BRK.service"
else echo "deploy: $U_BRK.service NOT restarted: $live live run(s) would lose their sockets. Restart it by hand when they are done."; fi
# memory (hms, M7.0): needs the broker with the memory address (AO_MEMORY_URL in the env files above; ops/memory/install.sh starts ao-hms.service; the broker reads it at start). The seed makes the shared, agent and project namespaces
# complete and imports the curated notes as active notes by the owner; it is repeatable and touches no project outside this product's `ao-` names. If the broker was not restarted (a run is live) it says so and does not fail the deploy.
# `systemctl restart` returns when the broker process has started, not when its admin socket exists: the seed waits for the socket (up to 30 s) instead of racing the broker's start.
for _ in $(seq 1 60); do [ -S $APP_HOME/run/admin/broker.sock ] && break; sleep 0.5; done
if [ "$MEMORY" = yes ] && ! aorun memory seed --seed-dir $R/seed; then
  echo "deploy: ao memory seed did NOT finish (the broker may still run its old binary: restart ao-broker when no run is live, then run it again)"
fi
# ---------- health (LLD 5.1 step 5) and the rollback (5.2) ----------
# healthy = /healthz answers ok and db, the revision expected, the schema the binary has (or ahead of it only by additive migrations, which the binary states) and, unless the app
# runs no engine (AO_ENGINE=0), an engine loop younger than 60 s (the watchdog's limit). Polled every 2 s for up to 60 s.
noeng=false; [ "$(ae AO_ENGINE)" != 0 ] || noeng=true
healthy() {
  local body="" i
  for ((i = 0; i < 60; i += 2)); do
    body=$(curl -s -m 2 "http://127.0.0.1:$APP_PORT/healthz" || true)
    if jq -e --arg r "$1" --argjson noeng $noeng '.ok == true and .db == true and .revision == $r and (.schema == .binary_schema or (.schema > .binary_schema and (.schema_ahead_additive // 0) > 0))
        and ($noeng or (.engine.loop_age_s // 1e9) < 60)' <<<"$body" >/dev/null 2>&1; then echo "deploy: healthy: $body"; return 0; fi
    sleep 2
  done
  echo "deploy: NOT healthy after 60 s. Expected revision $1; the last /healthz answer: ${body:-none (no answer on 127.0.0.1:$APP_PORT)}"; return 1
}
rev=$(cat "$R/REVISION")
# a deploy by hand of production holds ops/autodeploy.sh until main moves (a rollback is not undone by the next tick)
held() { [ -n "$MAIN_ONLY" ] && [ -z "${PARANOIA_AUTODEPLOY:-}" ] || return 0; install -d -m 0700 /var/lib/paranoia/autodeploy
  printf '%s %s\n' "$1" "$(git -C /var/lib/paranoia/src/agent-orchestrator.git rev-parse -q --verify refs/heads/main 2>/dev/null || true)" > /var/lib/paranoia/autodeploy/hold; }   # with main's tip as root's mirror last saw it
# the template environment's image on the runtime stack (design v3 M4 §7): queued once the new binary is healthy, never waited for, so the install's time does not grow; the app's
# own loop finishes the build (a transient unit) and the Health page shows it. `ao image template-build` checks the template's image (one walled start, at most 2 minutes) and
# queues only when it lacks what a harness needs (a fresh install's alpine). It is bounded: a command that hangs is killed at 5 minutes and the deploy goes on, ok.
template_image() { (cd $APP_HOME && timeout -k 10 300 sudo -u $APP_U -H env "${AENV[@]}" XDG_RUNTIME_DIR=/run/user/$(id -u $APP_U) $APP/ao image template-build) 2>&1 | sed 's/^/deploy: /' || true; }
# and the egress proxy still serves this release's helper and squid.conf, attached to every run network (what the RUNNING proxy reads, not only the files). It was refreshed
# before migrate; one that fails this check now does not roll the app back (the app is healthy and a rollback repairs no proxy): the deploy fails in words and the next one refreshes it
proxy_serves() { bash "$R/ops/squid/refresh.sh" $APP_U $SQUID_PREFIX $INST_LABEL "$R" --check 2>&1 | sed 's/^/deploy: /'; }
if healthy "$rev"; then record_deployed "$rev"; held "$rev"; template_image
  proxy_serves || { note "the egress proxy does not serve its release; no rollback: the next deploy refreshes it"; exit 4; }
  echo "deploy: ok revision $rev"; exit 0
fi
if [ $app_swap = 0 ]; then echo "deploy: FAILED, and there is nothing to roll back to: the binary that ran before is this one (or none passed a health check). Nothing was restored."; exit 1; fi
nonadd=$(pgsu "select coalesce(string_agg(version::text, ', ' order by version), '') from ao.schema_version where version > $v0 and compat <> 'additive'" -d $DB 2>/dev/null) \
  || nonadd="unknown (the database did not answer)"
back() { cp -p $1.prev $1.new && mv -f $1.new $1; }   # a new file renamed into place: the running binary is never written to
if [ -n "$nonadd" ]; then
  # owner ruling 2026-11-14: no failure waits for a person. The previous binary cannot read this schema, so the database goes back to this deploy's backup, with the binaries.
  # What changed since this deploy's backup (cards, runs, settings) is lost; the backup stays in place. Env files, units and trees stay the new release's (as the binary rollback).
  echo "deploy: FAILED. This deploy applied migrations the previous binary cannot read (not additive: $nonadd): restoring by itself this deploy's backup ${dump:-none} and the previous binaries."
  [ -n "$dump" ] && [ -s "$dump" ] || { echo "deploy: RESTORE IMPOSSIBLE: no backup of this deploy (a first deploy has none). The install is left as it is. Exit 1."; exit 1; }
  systemctl stop $U_APP.service $U_BRK.service
  sql=$(mktemp); { echo 'DROP SCHEMA ao CASCADE;'; pg_restore -f - "$dump"; } > "$sql" || { echo "deploy: pg_restore could not read $dump"; : > "$sql"; }   # whole, or not at all: a cut stream would commit half
  if [ -s "$sql" ] && sudo -u postgres psql -p $PG_PORT -d $DB -1 -q -v ON_ERROR_STOP=1 -f "$sql" < /dev/null; then echo "deploy: database restored from $dump"
  else echo "deploy: the database restore from $dump FAILED (the transaction left the database as it was); the previous binaries are put back anyway"; fi; rm -f "$sql"
  back $APP/ao && echo "deploy: app binary back to the previous one (revision ${prevrev:-unknown})"
  [ $brk_swap = 0 ] || { back $BRK/ao-broker && echo "deploy: broker binary back to the previous one"; }
  systemctl reset-failed $U_APP.service $U_BRK.service 2>/dev/null || true; systemctl start $U_BRK.service $U_APP.service   # a unit that failed often meanwhile is held by its start limit
  if healthy "$prevrev"; then echo "deploy: RESTORED: revision $rev failed its health check; revision $prevrev runs again on the database of $dump. Exit 1."
  else echo "deploy: RESTORED, but revision $prevrev is not healthy either: look at journalctl -u $U_APP.service. Exit 1."; fi
  exit 1
fi
echo "deploy: FAILED. Rolling back by itself: this deploy applied no migration the previous binary cannot read (none, or only additive ones above $v0), so the data stays."
back $APP/ao && echo "deploy: app binary back to the previous one (revision ${prevrev:-unknown})"
[ $brk_swap = 0 ] || { back $BRK/ao-broker && echo "deploy: broker binary back to the previous one"; }
systemctl reset-failed $U_APP.service 2>/dev/null || true; systemctl restart $U_APP.service && echo "deploy: restarted $U_APP.service"
[ "${brk_restarted:-0}" = 0 ] || { systemctl restart $U_BRK.service && echo "deploy: restarted $U_BRK.service"; }
if healthy "$prevrev"; then echo "deploy: ROLLED BACK: revision $rev failed its health check; revision $prevrev runs again, on the same data. Exit 1."
else echo "deploy: ROLLED BACK, but revision $prevrev is not healthy either: look at journalctl -u $U_APP.service. Exit 1."; fi
exit 1
