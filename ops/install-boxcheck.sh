#!/usr/bin/env bash
# ops/install-boxcheck.sh : the box check's units (ops/units/paranoia-boxcheck.{service,timer}, ops/box-check.sh) from the release, as root: production only (ops/instance.sh
# MAIN_ONLY). ops/install.sh and ops/deploy.sh both run it, like ops/install-backup.sh. Idempotent: a unit with the same bytes is not written. The timer is enabled once, at its
# first install: a timer turned off stays off.
set -euo pipefail
R=$(cd "$(dirname "$0")/.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"
[ -n "$MAIN_ONLY" ] || { echo "RESULT boxcheck_timer=none (an instance shares the host's check)"; exit 0; }
first=yes; [ ! -e /etc/systemd/system/paranoia-boxcheck.timer ] || first=no
ch=no; for u in paranoia-boxcheck.service paranoia-boxcheck.timer; do if put_unit "$R/ops/units/$u" $u; then ch=yes; fi; done
[ $ch = no ] || systemctl daemon-reload
[ "$first" = no ] || systemctl enable --now paranoia-boxcheck.timer >/dev/null 2>&1
echo "RESULT boxcheck_timer=$(systemctl is-enabled paranoia-boxcheck.timer 2>&1)$([ "$first" = yes ] && echo " (enabled at its first install)" || echo " (left as it was)")"
