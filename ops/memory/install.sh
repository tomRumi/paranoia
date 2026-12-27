#!/usr/bin/env bash
# Memory side of the box install (M7.0), idempotent, as root, from a release (ops/release.sh); ops/install.sh calls it. The product's memory is harness-memory (hms), run by ao-hms.service as its own user ao_hms.
#   /usr/local/bin/hms         root-owned copy of the release's bin/hms: root's own build of hms at the pin (ops/build.sh; the CI user's build, ci/box/memory-ci.sh, is for the tests only)
#   /srv/ao_hms                hms's home (markdown notes in git, the index), ao_hms only
#   ao-broker.service          not here: its unit (the token directory on its ReadWritePaths) is rendered by ops/deploy.sh at its swap, with the binary it runs
#   /srv/ao_broker/hms-tokens  the token directory: the broker writes one file per namespace (pkg/memory/tokens.go), hms reads it through the group. Owner ao_broker, group ao_hms, 2750
#                              (setgid: every file the broker makes there carries the group). hms refuses a token file or directory that group or others may write.
# The token writer of memory-rag (ops/memory/ao-memory-token and its socket units) is gone: hms does not need the file to belong to its own user. Its installed copies are removed here.
# The address, no secret: AO_MEMORY_URL (and an instance's AO_MEMORY_TOKENS_DIR) in broker.env and app.env, which ops/deploy.sh renders whole (ops/instance.sh env_files, R37); it acts
# when the broker restarts, which is deploy.sh's step (the switch).
# AO_INST names the install (ops/instance.sh; empty = production, these paths as always). An instance's hms is its own copy, user, home, port and unit; the production
# /usr/local/bin/hms is never touched by an instance.
# HMS_WIKI: a checkout of the memory repository (facts/, notes/, wiki/, as hms keeps it) to start a NEW home from (a restore, LLD 3.1); a home that exists is never replaced.
set -euo pipefail
R=$(cd "$(dirname "$0")/../.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"
# production takes only a release of main; an instance (AO_INST, every name its own) is the throwaway path and takes any release
[ -n "$N" ] || { . "$R/ops/main-only.sh"; main_release_or_refuse "$R" "memory install" || exit 1; }
HMS_BIN=$R/bin/hms
TOKDIR=$BRK_HOME/hms-tokens
URL=http://127.0.0.1:$HMS_PORT
[ -x "$HMS_BIN" ] || { echo "memory install: $HMS_BIN is missing: install from a release that carries hms (ops/release.sh, HMS_COMMIT in ops/pins.txt)"; exit 1; }
id $HMS_U >/dev/null 2>&1 || useradd --system -d $HMS_DIR -M -s /usr/sbin/nologin $HMS_U
fresh=no; [ -d $HMS_DIR/memory ] || fresh=yes
install -d -o $HMS_U -g $HMS_U -m 0700 $HMS_DIR
install -d -o $BRK_U -g $HMS_U -m 2750 "$TOKDIR"
setfacl -m u:$HMS_U:x $BRK_HOME   # to reach the token directory, nothing else of the broker's home
install -d -o root -g root -m 0755 $ROOTBIN
bin_changed=no; cmp -s "$HMS_BIN" $ROOTBIN/hms || { bin_changed=yes; install -o root -g root -m 0755 "$HMS_BIN" $ROOTBIN/hms.new && mv -f $ROOTBIN/hms.new $ROOTBIN/hms; }
if [ $fresh = yes ] && [ -n "${HMS_WIKI:-}" ]; then
  [ -d "$HMS_WIKI" ] || { echo "memory install: the wiki checkout $HMS_WIKI is not there"; exit 1; }
  rsync -a "$HMS_WIKI/" $HMS_DIR/memory/; chown -R $HMS_U:$HMS_U $HMS_DIR/memory
  echo "memory install: the new home starts from the checkout $HMS_WIKI"
elif [ -n "${HMS_WIKI:-}" ]; then echo "memory install: $HMS_DIR/memory exists, the checkout $HMS_WIKI is not used (a restore starts a new home only)"; fi
sudo -u $HMS_U env HMS_HOME=$HMS_DIR $ROOTBIN/hms init </dev/null   # repeatable; never downloads a model (no --yes)
[ $fresh = no ] || [ -z "${HMS_WIKI:-}" ] || sudo -u $HMS_U env HMS_HOME=$HMS_DIR $ROOTBIN/hms rescan </dev/null
render "$R/ops/units/ao-hms.service" > /etc/systemd/system/$U_HMS.service.new
if cmp -s /etc/systemd/system/$U_HMS.service.new /etc/systemd/system/$U_HMS.service; then rm -f /etc/systemd/system/$U_HMS.service.new; else chmod 0644 /etc/systemd/system/$U_HMS.service.new; mv /etc/systemd/system/$U_HMS.service.new /etc/systemd/system/$U_HMS.service; hms_changed=yes; fi
# the curation socket (PAR-232): `hms curate` for the broker, run as hms's user by systemd, one process a request
install -o root -g root -m 0755 "$R/ops/memory/ao-hms-curate" $ROOTBIN/ao-hms-curate.new && mv -f $ROOTBIN/ao-hms-curate.new $ROOTBIN/ao-hms-curate
curate_changed=no
for u in socket @.service; do
  f=/etc/systemd/system/$U_HMS-curate$([ $u = socket ] && echo .socket || echo @.service); t=ao-hms-curate$([ $u = socket ] && echo .socket || echo @.service)
  render "$R/ops/units/$t" > "$f.new"
  if cmp -s "$f.new" "$f"; then rm -f "$f.new"; else chmod 0644 "$f.new"; mv "$f.new" "$f"; curate_changed=yes; fi
done
# memory-rag's token writer, if an older revision installed it
if [ -z "$N" ] && [ -f /etc/systemd/system/ao-memory-token.socket ]; then
  systemctl disable --now ao-memory-token.socket >/dev/null 2>&1 || true
  rm -f /etc/systemd/system/ao-memory-token.socket /etc/systemd/system/ao-memory-token@.service /usr/local/sbin/ao-memory-token /usr/local/sbin/ao-memory-token.conf
fi
# hms's embedder, Ollama (one per box, production's): its memory bound as a drop-in (ops/units/ollama-limits.conf, review 2026-12-12 B3), so it holds whichever unit runs it,
# ours (ops/box.sh) or the one of Ollama's own install script. A changed bound acts at Ollama's next start; a running embedder is not cut off for it.
if [ -z "$N" ] && [ -e /etc/systemd/system/ollama.service ]; then
  install -d -m 0755 /etc/systemd/system/ollama.service.d
  cmp -s "$R/ops/units/ollama-limits.conf" /etc/systemd/system/ollama.service.d/paranoia-limits.conf || { install -m 0644 "$R/ops/units/ollama-limits.conf" /etc/systemd/system/ollama.service.d/paranoia-limits.conf; echo "memory install: ollama memory bound written"; }
fi
# restarted only when its binary or unit changed or it is not running: a second install changes nothing
systemctl daemon-reload; systemctl enable $U_HMS.service >/dev/null 2>&1
if [ "${hms_changed:-}" = yes ] || [ "$bin_changed" = yes ] || ! systemctl is-active --quiet $U_HMS.service; then systemctl restart $U_HMS.service; echo "RESULT hms_restarted=yes"; else echo "RESULT hms_restarted=no"; fi
systemctl enable $U_HMS-curate.socket >/dev/null 2>&1
if [ $curate_changed = yes ] || ! systemctl is-active --quiet $U_HMS-curate.socket; then systemctl restart $U_HMS-curate.socket; fi
echo "memory install: ok (hms on $URL, token directory $TOKDIR)"
