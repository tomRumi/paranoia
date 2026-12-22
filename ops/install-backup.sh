#!/usr/bin/env bash
# ops/install-backup.sh : the nightly backup's units (ops/units/paranoia-backup.{service,timer}, ops/nightly-backup.sh) from the release, as root: production only (ops/instance.sh
# MAIN_ONLY). ops/install.sh and ops/deploy.sh both run it, so a release that changes the units reaches a box that only deploys. Idempotent: a unit with the same bytes is not written.
# The timer is enabled once, at its first install: a timer turned off stays off. restic comes with the box's packages (ops/box.sh); without it the backup's status says so each night.
set -euo pipefail
R=$(cd "$(dirname "$0")/.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"
[ -n "$MAIN_ONLY" ] || { echo "RESULT backup_timer=none (an instance has no nightly backup)"; exit 0; }
first=yes; [ ! -e /etc/systemd/system/paranoia-backup.timer ] || first=no
ch=no; for u in paranoia-backup.service paranoia-backup.timer; do if put_unit "$R/ops/units/$u" $u; then ch=yes; fi; done
[ $ch = no ] || systemctl daemon-reload
[ "$first" = no ] || systemctl enable --now paranoia-backup.timer >/dev/null 2>&1
command -v restic >/dev/null || echo "install-backup: restic is not installed: the nightly backup fails until ops/box.sh installs it"
echo "RESULT backup_timer=$(systemctl is-enabled paranoia-backup.timer 2>&1)$([ "$first" = yes ] && echo " (enabled at its first install)" || echo " (left as it was)")"
