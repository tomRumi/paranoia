#!/usr/bin/env bash
# M2.1: the wall tests must be able to FAIL (rule 13, like A10 for the engine). pkg/naive (built only with -tags breakfixture) switches each wall of the launcher off by name
# (AO_NAIVE=<name>). For every wall this runs the tests that are supposed to catch it with the wall off and demands RED, then the same tests on the same build with the wall on
# and demands GREEN. Walls: internal (the run network is a normal one), romode (/work is writable in ro), readonlyfs (the root file system is writable), capdrop (capabilities
# kept), memlimit (no memory limit), sharednet (all runs on one network), neverhost (the real site may be put on a list).
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh; . ops/pins.txt
export XDG_RUNTIME_DIR=/run/user/$(id -u)
ci/stack need wall >/dev/null 2>&1 || { fail "wall stack"; finish; }
REAL=$(real_site_host)   # the owner's real site (owner-config), or a stand-in name
export AO_WALL=1 AO_REQUIRE_WALL=1 AO_WALL_DIR=/srv/ao_ci/data/wall AO_WALL_ENV_IMAGE=$(podman image inspect localhost/aoci-env:1 --format '{{index .RepoDigests 0}}') AO_WALL_PY_IMAGE=$IMG_PY AO_WALL_PROBE=$PWD/ci/wall/probe AO_WALL_STACK=$PWD/ci/stack AO_WALL_REAL_HOST=$REAL
clean() { for n in $(podman network ls --filter label=ao.instance=ci-wall --format '{{.Name}}'); do podman network disconnect $n aoci-wall-squid >/dev/null 2>&1; podman network rm $n >/dev/null 2>&1; done; find /srv/ao_ci/data/wall/lists -name '*.list' ! -name never.list -delete 2>/dev/null; }   # only what carries our label
clean; trap clean EXIT
LOGD=/srv/ao_ci/data/breakwall; mkdir -p $LOGD
go test -tags breakfixture -c -o $LOGD/launcher.test ./pkg/launcher && pass "launcher tests built with -tags breakfixture" || { fail "build"; finish; }
first_fail() { grep -E '^(    wall_test.go|--- FAIL)' "$1" | head -n 1 | cut -c1-150; }
rail() { # name regexp; run where go test runs it, in the package's folder
  local n=$1 re=$2
  (cd pkg/launcher && AO_NAIVE=$n $LOGD/launcher.test -test.count=1 -test.run "$re" -test.v > $LOGD/$n-red.log 2>&1) && fail "wall $n: GREEN with the wall off ($re): the tests cannot see it" || pass "wall $n: RED with the wall off: $(first_fail $LOGD/$n-red.log)"
  (cd pkg/launcher && AO_NAIVE= $LOGD/launcher.test -test.count=1 -test.run "$re" -test.v > $LOGD/$n-ctl.log 2>&1) && pass "wall $n: control GREEN, same build, wall on" || { fail "wall $n: control RED"; first_fail $LOGD/$n-ctl.log; }
}
rail internal   'TestWallRunHasItsOwnInternalNetwork|TestWallEgress'
rail romode     'TestWallReadOnlyMode'
rail readonlyfs 'TestWallReadOnlyMode'          # needs a place the unprivileged agent could write if the root were writable: /var/tmp
rail capdrop    'TestWallLimitsAreReal'
rail memlimit   'TestWallLimitsAreReal|TestWallMemoryPidsAndTheOOMKill'
rail sharednet  'TestWallTwoRuns'
rail neverhost  'TestWallARunCannotBeGivenTheRealHost'
finish
