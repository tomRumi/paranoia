#!/usr/bin/env bash
# GT_PG=eg ops/gt.sh <go test args...>   (GT_PG: use the disk Postgres ci/engine/pg.sh made, for long tests)
# ops/gt.sh <go test args...> : sync to a tree of its own (/srv/ao_ci/work/gt, not the gate's tree: a run in progress is never touched), then run go test there against the CI Postgres
# (a quick loop while building tests; ci/run.sh is the real gate).
set -euo pipefail; cd "$(dirname "$0")/.."; . ops/box-env.sh
ops/sync.sh --work >/dev/null
q=$(printf '%q ' "$@")
envs=""; for v in $(env | grep -E '^(WALK_|CI_FORM|MUT_|FLAKE_)' | cut -d= -f1); do envs="$envs $v=${!v}"; done
ssh "$BOX_CI" "cd /srv/ao_ci/work/gt && . ci/lib.sh && { ci/stack need pg || ci/lock.sh ci/stack up pg; } >/dev/null && if [ -n \"${GT_PG:-}\" ]; then export AO_TEST_DSN=\"host=/srv/ao_ci/pg-${GT_PG:-}/sock user=ao_ci dbname=postgres\"; else export AO_TEST_DSN=\"host=\$PGSOCK user=ao_ci dbname=postgres\"; fi; export; env$envs nice -n ${GT_NICE:-10} go test -count=1 $q"
