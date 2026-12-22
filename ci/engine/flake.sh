#!/usr/bin/env bash
# EG6, the flake rule (backlog "Engine gate" 6): ci/engine/flake.sh N SUITE [load]
#   SUITE: unit        go test of pkg/engine, pkg/graph, pkg/seed, pkg/store, pkg/evidence, pkg/launcher
#          adversarial the adversarial suite A1-A19 (ci/engine/suite.sh), real podman
#          movetable   EG2 (short form)
#          walk        EG3, a 10,000-step walk (10 episodes of 1,000), a fresh seed for every run
#          invariants  EG1 (the corruption proofs and the gallery)
#   load: busy loops on every CPU (stress-ng is not on the box) for the whole run, so that "under load" is the same for every suite
# It runs the suite N times IN A ROW, with no retry. A failure stops the loop, keeps the log, and prints it: any failure is a bug until the cause is found. Timeouts are the design's
# own numbers (the suites set them); this script adds none. Logs: /srv/ao_ci/data/flake/<suite>-<idle|load>/run-<n>.log
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
N=${1:?usage: flake.sh N SUITE [load]}; SUITE=${2:?}; MODE=${3:-idle}
# Every suite has a Postgres of its own on disk (ci/engine/pg.sh), so a flake run can never fill or restart the shared CI Postgres that every other worker uses; the adversarial
# suite stops and restarts its Postgres on purpose (T2), and pg_container follows PGSOCK, so it stops this one.
export PGSOCK=/srv/ao_ci/pg-flake-$SUITE/sock CI_FORM=short
export AO_TEST_DSN="$(ci/engine/pg.sh up flake-$SUITE)"
L=/srv/ao_ci/data/flake/$SUITE-$MODE; rm -rf "$L"; mkdir -p "$L"
BUSY=()
if [ "$MODE" = load ] && [ -z "${FLAKE_NOBUSY:-}" ]; then   # FLAKE_NOBUSY=1: somebody else (the soak, one set of busy loops) is the load
  for i in $(seq 1 "$(nproc)"); do ( while :; do :; done ) & BUSY+=($!); done
  trap 'kill "${BUSY[@]}" 2>/dev/null' EXIT
fi
run_once() { # $1 = run number
  case $SUITE in
    unit)        go test -count=1 ./pkg/engine/... ./pkg/graph ./pkg/seed ./pkg/store/... ./pkg/evidence ./pkg/launcher ;;
    invariants)  go test -count=1 -run 'TestGalleryIsHealthy|TestEveryInvariantCanFail|TestGoldenPathToDone|TestDoneCard' ./ci/engine/gate ;;
    movetable)   go test -count=1 -timeout 30m -run 'TestMoveTable' ./ci/engine/gate ;;
    walk)        WALK_SEED=$((1000 + $1)) WALK_STEPS=10000 WALK_EPISODE_STEPS=1000 go test -count=1 -timeout 30m -run 'TestWalk$' ./ci/engine/gate ;;
    adversarial) CI_LOCK_WAIT=${CI_LOCK_WAIT:-86400} ci/lock.sh ci/engine/suite.sh ;;   # one run at a time with every other suite: it owns fixed ports, directories and instance labels, so ci/run.sh and the nightly wait for it and it waits for them
    *) echo "unknown suite $SUITE"; return 2 ;;
  esac
}
[ "$SUITE" != adversarial ] || { mkdir -p bin; go build -o bin/ ./cmd/... && go build -o bin/engd ./ci/engine/engd; }
ok=0; t0=$SECONDS
for n in $(seq 1 "$N"); do
  if run_once "$n" > "$L/run-$n.log" 2>&1; then ok=$((ok+1)); echo "run $n/$N: green ($((SECONDS-t0)) s elapsed)"; rm -f "$L/run-$n.log"
  else echo "run $n/$N: RED (log $L/run-$n.log)"; grep -E 'FAIL|panic|WALK FAILED|^---' "$L/run-$n.log" | head -n 15; echo "FLAKE: $SUITE $MODE failed on run $n after $ok green runs in a row"; exit 1; fi
done
echo "FLAKE: $SUITE $MODE: $ok of $N runs green in a row, $((SECONDS-t0)) s"
