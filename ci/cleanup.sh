#!/usr/bin/env bash
# The tail of ci/run-all, run while the CI lock is held: finished work and soak trees older than 3 days go, and dangling podman images are pruned. Dangling only: tagged CI images
# (ao-tools-*, aoci-env) are never touched. A tree goes only when ALL of this holds, because the lock does not cover every user of /srv/ao_ci:
#   - it is not work/gt (the persistent tree ops/gt.sh and ops/sync.sh use without the lock; rsync -a keeps old mtimes there) and not work/v2-pins (pinned binaries);
#   - no live process uses it: lsof +D prints a line for every open file, cwd and mapped file under it, so any output means in use (its exit code is not used: it is 1 after a warning even when it lists; lsof is on the box, /usr/bin/lsof; ci/engine/chaos.sh runs from soak/$TAG without the lock);
#   - its NEWEST change is older than the limit: the largest ctime in the tree (find -printf %C@), which rsync cannot preserve, not the top directory's mtime.
#   - data/ is swept for hc.* only (the rest of data/ is evidence and live files).
# AO_CI_ROOT points the proof at a stand-in tree (ci/cleanup_test.sh); AO_CI_KEEP_DAYS is the age limit (decimals allowed); AO_CI_NO_PODMAN skips the image prune.
set -uo pipefail
ROOT=${AO_CI_ROOT:-/srv/ao_ci}; DAYS=${AO_CI_KEEP_DAYS:-3}
. "$(dirname "${BASH_SOURCE[0]}")/rm.sh"   # ci_rm
command -v lsof >/dev/null || { echo "cleanup: lsof is not installed: nothing is removed (a tree in use cannot be told)" >&2; exit 1; }
now=$(date +%s)
# work/ and soak/ trees, and the harness contract's run trees (data/hc.*: ci/harness-contract/run.sh makes one per run and ci_rm removes it at its end; a run that was killed leaves it, and a
# container wrote into it): the same rules for all three
for d in work soak data; do
  [ -d "$ROOT/$d" ] || continue
  for t in "$ROOT/$d"/*/ "$ROOT/$d"/.[!.]*/; do
    t=${t%/}; [ -d "$t" ] && [ ! -L "$t" ] || continue
    case ${t##*/} in gt|v2-pins) continue;; esac
    [ "$d" = data ] && case ${t##*/} in hc.*) ;; *) continue;; esac
    [ -n "$(lsof -w +D "$t" 2>/dev/null)" ] && { echo "cleanup: kept $t (a live process uses it)"; continue; }
    newest=$(find "$t" -printf '%C@\n' 2>/dev/null | sort -n | tail -n 1)
    [ -n "$newest" ] || continue
    awk -v n="$now" -v c="$newest" -v d="$DAYS" 'BEGIN { exit !(n - c > d * 86400) }' || continue
    echo "$t"; ci_rm "$t"
  done
done
[ -n "${AO_CI_NO_PODMAN:-}" ] || podman image prune -f >/dev/null 2>&1 || true
