#!/usr/bin/env bash
# Production test 2 on the walled launcher and the broker: 2a clean restart, 2b Postgres down at start and restarted in flight, 2c kill -9 with five runs.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
# Test 2 stops and restarts its Postgres on purpose (2b, 2d: suite.sh t2 stops $(pg_container), which follows PGSOCK). On the shared CI Postgres that took the database from whatever ran
# beside it in run-all (M5.6 lost its database to it). So it has a Postgres of its own, like the flake runs (ci/engine/flake.sh).
export PGSOCK=/srv/ao_ci/pg-t02/sock; ci/engine/pg.sh up t02 >/dev/null || { echo "FAIL  the Postgres of test 2 did not come up"; exit 1; }
trap 'ci/engine/pg.sh down t02' EXIT
. ci/prod/walls-stack.sh; . ci/prod/lib.sh
t2
finish
