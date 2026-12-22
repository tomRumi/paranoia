#!/usr/bin/env bash
# ops/install-watchdog.sh : the watchdog (backlog I1.1, design 13.3) from the release, as root: production only (ops/instance.sh WATCHDOG). ops/install.sh and ops/deploy.sh both run it
# (ci/gates/deploy-refreshes.sh), so a release that changes the script or its units reaches a box that only deploys. Idempotent: a file with the same bytes is not written.
# A user timer of ao_app, outside the app's unit, every minute. It reads /healthz and pushes through the broker's admin socket; it holds no secret.
# Limit (runbook line): when the broker is down as well, nothing reaches the phone; the watchdog's journal says so (journalctl --user -u ao-watchdog as ao_app) and Health states it.
# Its addresses (AO_ADMIN_SOCK, AO_WATCHDOG_HEARTBEAT) are in app.env (ops/instance.sh env_files). The timer is enabled once, at its first install: a timer turned off stays off.
set -euo pipefail
R=$(cd "$(dirname "$0")/.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"
[ -n "$WATCHDOG" ] || { echo "RESULT watchdog_timer=none (this install has no watchdog)"; exit 0; }
cmp -s $R/ops/watchdog/ao-watchdog /srv/ao_app/bin/ao-watchdog || install -o ao_app -g ao_app -m 0755 $R/ops/watchdog/ao-watchdog /srv/ao_app/bin/ao-watchdog
install -d -o ao_app -g ao_app /srv/ao_app/.config /srv/ao_app/.config/systemd /srv/ao_app/.config/systemd/user
first=yes; [ ! -e /srv/ao_app/.config/systemd/user/ao-watchdog.timer ] || first=no
for u in ao-watchdog.service ao-watchdog.timer; do cmp -s $R/ops/units/$u /srv/ao_app/.config/systemd/user/$u || install -o ao_app -g ao_app -m 0644 $R/ops/units/$u /srv/ao_app/.config/systemd/user/$u; done
asu ao_app 'systemctl --user daemon-reload' >/dev/null 2>&1
[ "$first" = no ] || asu ao_app 'systemctl --user enable --now ao-watchdog.timer' >/dev/null 2>&1
echo "RESULT watchdog_timer=$(asu ao_app 'echo "$(systemctl --user is-enabled ao-watchdog.timer) $(systemctl --user is-active ao-watchdog.timer)"' 2>&1)$([ "$first" = yes ] && echo " (enabled at its first install)" || echo " (left as it was)")"
