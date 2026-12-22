#!/usr/bin/env bash
# ci/engine/leftovers.sh TAG : before a soak of this tag starts. A soak of the same tag that is still alive is refused (exit 3: two supervisors of one tag fight over its ports, database and lock);
# engines of the tag whose supervisor is gone are killed, because the next run would share their web ports and crash-loop on them (slice-5 review, point iii). Only this tag's: other
# tags' soaks are not touched. Prints what it did; the patterns are anchored on the full command line, so neither pgrep nor this script can match itself.
set -uo pipefail
TAG=${1:?usage: leftovers.sh TAG}; U=$(id -u)
ROOT=${SOAK_ROOT:-/srv/ao_ci/soak}/$TAG; OUT=${CHAOS_OUT:-/srv/ao_ci/data/chaos}/$TAG
if pgrep -u "$U" -f "bin/chaos -dir $OUT " >/dev/null || systemctl --user is-active --quiet "ao-soak-$TAG.service" 2>/dev/null; then
  echo "chaos.sh: a soak with tag $TAG is still running (stop it first: systemctl --user stop ao-soak-$TAG)"; exit 3
fi
n=$(pgrep -u "$U" -f -c "^$ROOT/src/bin/engd chaos\$" || true)
if [ "${n:-0}" -gt 0 ]; then
  pkill -KILL -u "$U" -f "^$ROOT/src/bin/engd chaos\$"
  for _ in $(seq 1 50); do pgrep -u "$U" -f "^$ROOT/src/bin/engd chaos\$" >/dev/null || break; sleep 0.1; done
  echo "chaos.sh: killed $n engine(s) left by an earlier soak of tag $TAG"
fi
exit 0
