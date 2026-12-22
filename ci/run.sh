#!/usr/bin/env bash
# ci/run.sh [feature/script] : lint, unit tests, permanent gates, then one suite script, ci/features/<feature>/<script>.sh (e.g. cards/board). One at a time.
set -euo pipefail; shopt -s nullglob
item=${1:-}
cd /srv/ao_ci/src
# The lock (ci/lock.sh, shared with ci/box/run.sh) is held by lock.sh itself, not by a file descriptor the suite inherits: a daemon that outlives the run cannot hold it. Always through lock.sh: it knows whether this process is already below the holder.
# CI_MAX = 1.5 x the normal wall time (data/runall/*.sec of the full run of 13 Nov, the lanes in parallel, so alone it is shorter): the checks alone 1080 s -> 27m; with an item, the checks + the slowest
# item (M0.1, 1242 s; the others 0 to 596 s) 2322 s -> 58 min -> 1h.
/srv/ao_ci/src/ci/lock.sh --held || exec env CI_MAX=${CI_MAX:-$([ -z "$item" ] && echo 27min || echo 1h)} CI_JOB="run.sh ${item:-checks}" /srv/ao_ci/src/ci/lock.sh /srv/ao_ci/src/ci/run.sh "$@"
ci/stack up pg   # the checks' tests need the Postgres: the owner starts it first, the rest of the stack after the checks have built bin/
ci/checks.sh
# the shared stack has one owner (ci/stack): it is brought up here, under the lock, before the item; the item only attaches (ci/stack need)
ci/stack up
[ -z "$item" ] || AO_ITEM_PID=$$ "ci/features/$item.sh"
echo "RUN OK ${item:-checks}"
