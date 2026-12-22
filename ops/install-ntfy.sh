#!/usr/bin/env bash
# ops/install-ntfy.sh : the install's own ntfy server (its user, data directory, the binary at ops/pins.txt NTFY_VERSION and its unit), as root from a release. ops/install.sh and
# ops/deploy.sh both run it (ci/gates/deploy-refreshes.sh), so a new pin or unit reaches a box that only deploys. Idempotent: ntfy restarts only when its binary or its unit changed
# (or it is not running); a restart only delays a push (the broker retries what may pass). The publisher account and its token are ops/install.sh's, made once.
set -euo pipefail
R=$(cd "$(dirname "$0")/.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"
NTFY_BASE=$(ntfy_base)   # rendered into the unit as ntfy's base-url (ops/instance.sh render)
id $NTFY_U >/dev/null 2>&1 || useradd --system -d $NTFY_DIR -M -s /usr/sbin/nologin $NTFY_U
install -d -o $NTFY_U -g $NTFY_U -m 0700 $NTFY_DIR; install -d -o root -g root -m 0755 $ROOTBIN
ch=""
if ! { [ -x $ROOTBIN/ntfy ] && [ "$(cat $ROOTBIN/ntfy.version 2>/dev/null)" = "$NTFY_VERSION" ]; }; then   # the version file is written with the binary
  f=$(fetch "$NTFY_URL" "$NTFY_SHA256"); tar -xzf "$f" -C "$(dirname "$f")"
  install -o root -g root -m 0755 "$(dirname "$f")"/ntfy_${NTFY_VERSION}_linux_amd64/ntfy $ROOTBIN/ntfy.new; mv -f $ROOTBIN/ntfy.new $ROOTBIN/ntfy; rm -rf "$(dirname "$f")"
  echo "$NTFY_VERSION" > $ROOTBIN/ntfy.version; ch="binary $NTFY_VERSION"
fi
if put_unit "$R/ops/units/ao-ntfy.service.in" $U_NTFY.service; then systemctl daemon-reload; ch="${ch:+$ch, }unit"; fi
systemctl enable $U_NTFY.service >/dev/null 2>&1
if [ -n "$ch" ] || ! systemctl is-active --quiet $U_NTFY.service; then systemctl restart $U_NTFY.service; fi
for _ in $(seq 1 20); do curl -fs -m 2 http://127.0.0.1:$NTFY_PORT/v1/health >/dev/null && break; sleep 0.5; done
echo "RESULT ntfy_server=$(systemctl is-active $U_NTFY.service) ${ch:+(new: $ch)}${ch:-(unchanged)} base=$NTFY_BASE"
