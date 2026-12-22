#!/usr/bin/env bash
# Mac -> box. The Mac has no Go: build and test happen on the box.
#   ops/sync.sh         the GATE's tree, /srv/ao_ci/src: what ci/run.sh, ci/run-all and the ao_ci parts of the root halves run (ci/box/run.sh calls this before EVERY box run). Root runs nothing from it: ops/release.sh.
#                       It is refused, in words, while a CI run holds ci.lock: a sync swaps the scripts and Go files under a running suite and the run would call the new revision green
#                       (review 2026-11-11, A1). The receiving rsync is started under that lock (`flock -n ci.lock rsync`, the one lock of ci/lock.sh), so there is no gap between a check and the write.
#   ops/sync.sh --work  a tree of its own, /srv/ao_ci/work/gt, for a loop that only needs the source (ops/gt.sh, ops/fmt.sh). No run reads it; no lock.
# REVISION = the commit of HEAD, plus "-dirty" when the working tree differs from it: a dirty tree can be tested but a check refuses to call it deployed.
# SYNC_HOST, SYNC_SSH, SYNC_DEST, SYNC_WORK_DEST and CI_LOCK_FILE exist for the proof (ci/harness-proof/P0d-false-green.sh), which syncs into a directory of its own.
set -euo pipefail; cd "$(dirname "$0")/.."
[ -n "${SYNC_HOST:-}" ] || . ops/box-env.sh   # the CI user's ssh host: BOX_CI
host=${SYNC_HOST:-$BOX_CI}; rsh=${SYNC_SSH:-ssh}; L=${CI_LOCK_FILE:-/srv/ao_ci/ci.lock}
dest=${SYNC_DEST:-/srv/ao_ci/src/}; path="flock -n $L rsync"
[ "${1:-}" = --work ] && { dest=${SYNC_WORK_DEST:-/srv/ao_ci/work/gt/}; path="mkdir -p $dest && rsync"; }
rev=$(git rev-parse HEAD 2>/dev/null || echo uncommitted)
if [ -n "$(git status --porcelain --untracked-files=normal 2>/dev/null | grep -v ' REVISION$' || true)" ]; then rev="$rev-dirty"; fi
printf '%s\n' "$rev" > REVISION
rc=0; rsync -a --delete --exclude .git --exclude '*.bak' --exclude /bin -e "$rsh" --rsync-path="$path" ./ "$host:$dest" || rc=$?   # bin/ is the box's own build output: a sync must not pull it from under a running suite
if [ $rc != 0 ]; then
  $rsh "$host" "flock -n $L true" 2>/dev/null || { echo "sync: REFUSED: a CI run holds $L; syncing now would change the code under it. Wait for it to end (ssh $host 'flock $L true'), or use ops/sync.sh --work for a loop that only needs the source." >&2; exit 75; }
  exit $rc
fi
echo "sync: $rev"
