#!/usr/bin/env bash
# ops/memory/attach.sh : attach the memory service harness-memory (hms) to a running production install, as root, from that install's own release. ops/autodeploy.sh runs it
# for the Memory page's "Connect harness-memory" request (the deputy-owner's memory_connect makes the same request); by hand: bash /usr/local/lib/paranoia/<deployed>/ops/memory/attach.sh.
# It records AO_MEMORY=yes (ops/instance.sh) and deploys the same release again: ops/deploy.sh then installs hms from this release's bin/hms (ops/memory/install.sh), writes its
# address into the env files, restarts the app and the broker (ops/autodeploy.sh starts it only when no run is live) and seeds the namespaces. Idempotent.
# Exit 10: nothing changed (no hms in this release); else ops/deploy.sh's own exit.
set -euo pipefail
R=$(cd "$(dirname "$0")/../.." && pwd); . "$R/ops/pins.txt"; . "$R/ops/instance.sh"
[ -z "$N" ] || { echo "memory attach: an instance keeps its own memory service"; exit 2; }
[ -x "$R/bin/hms" ] || { echo "memory attach: this release has no hms binary ($R/bin/hms; HMS_COMMIT in ops/pins.txt): nothing changed"; exit 10; }
if [ "$(rec_of AO_MEMORY)" != yes ]; then
  install -d -m 0755 "$ETC"; { grep -v '^AO_MEMORY=' "$MARKER" 2>/dev/null || true; echo AO_MEMORY=yes; } > "$MARKER.new"; mv -f "$MARKER.new" "$MARKER"
  echo "memory attach: AO_MEMORY=yes recorded in $MARKER"
fi
rc=0; bash "$R/ops/deploy.sh" || rc=$?; exit $rc
