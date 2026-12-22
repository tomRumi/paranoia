#!/usr/bin/env bash
# ops/install-ci-units.sh : the CI user's units (ao_ci, linger on) from the release, as root: the dev-box layer only (ops/instance.sh CI_USER). ops/install.sh and ops/deploy.sh both run
# it (ci/gates/deploy-refreshes.sh), so a release that changes a CI unit reaches a box that only deploys. Each unit is written by ao_ci from root-owned copies in the release (root
# touches /srv/ao_ci only as that user, ci/gates/root-from-release.sh); a unit with the same bytes is not written. Writing a unit restarts nothing: a CI job that runs keeps running.
# The nightly full run is a Forgejo workflow (.forgejo/workflows/nightly.yml), not a timer here. The age-based CI cleanup (ci/cleanup.sh) has its own daily timer, enabled once, at its
# first install: a timer turned off stays off.
set -euo pipefail
R=$(cd "$(dirname "$0")/.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"
[ -n "$CI_USER" ] || { echo "RESULT ci_units=none (no CI user on this install)"; exit 0; }
first=$(asu ao_ci '[ -e ~/.config/systemd/user/ao-ci-cleanup.timer ] && echo no || echo yes')
ch=0; for u in ao-ci.service ao-ci-slice.service ao-ci-cleanup.service ao-ci-cleanup.timer; do
  r=$(sudo -u ao_ci -H bash -c "mkdir -p /srv/ao_ci/.config/systemd/user && F=/srv/ao_ci/.config/systemd/user/$u && cat > \$F.new && if cmp -s \$F.new \$F; then rm -f \$F.new; else mv -f \$F.new \$F && echo new; fi" < $R/ops/units/$u); [ "$r" != new ] || ch=$((ch + 1))
done
# an upgrade from the time the nightly was a timer: stop, disable and remove an ao-ci.timer that is there (idempotent: nothing to do on a box that never had one)
asu ao_ci 'f=~/.config/systemd/user/ao-ci.timer; [ ! -e "$f" ] || { systemctl --user disable --now ao-ci.timer; rm -f "$f"; }' >/dev/null 2>&1
asu ao_ci 'systemctl --user daemon-reload' >/dev/null 2>&1
[ "$first" = no ] || asu ao_ci 'systemctl --user enable --now ao-ci-cleanup.timer' >/dev/null 2>&1
echo "RESULT ci_units=$ch of 4 written anew (cleanup timer $(asu ao_ci 'systemctl --user is-enabled ao-ci-cleanup.timer' 2>&1))"
