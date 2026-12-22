#!/usr/bin/env bash
# A10: the adversarial tests must be able to FAIL. pkg/naive (built only with -tags breakfixture) switches each guard rail of the engine off by name (AO_NAIVE=<name>,...).
# For EVERY rail below this builds the test driver with the switch, runs the test that is supposed to catch it, and demands RED; then runs the same test on the same binary
# with the switch off and demands GREEN (so the switch is the only difference). A rail the tests cannot see would stay green, and fail this script.
# Rails (12): claim, recover, refund, janitor, inspect, txtimeout, reattach, slotlock, lease, owner, podmanbound, skipgate.
# The rails that switched a SQL string or a removal off (fence, rowlock, wiplock, remove) are mutants now: ci/engine/mutate.py edits a scratch copy and runs the same tests.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
LOGD=/srv/ao_ci/data/breakfix; mkdir -p $LOGD
go build -tags breakfixture -o bin/engd-break ./ci/engine/engd && pass "engd built with -tags breakfixture" || { fail "break build"; finish; }
grep -q naive_on < <(go list -f '{{.GoFiles}}' ./pkg/naive) && fail "naive_on.go is part of the normal build" || pass "a normal build does not contain the switches (pkg/naive/naive_on.go is excluded without the tag, On is the constant false)"
first_fail() { grep -E '^(FAIL|--- FAIL|    .*_test.go)' "$1" | head -n 1 | cut -c1-140; }
# rail <name> <AO_NAIVE value> suite <tests...>   |   rail <name> <AO_NAIVE value> unit <go test -run regexp>
rail() {
  local name=$1 naive=$2 kind=$3; shift 3; local red=$LOGD/$name-red.log ctl=$LOGD/$name-ctl.log rc
  if [ "$kind" = suite ]; then
    AO_NAIVE=$naive ENGD_BIN=bin/engd-break ci/engine/suite.sh "$@" > $red 2>&1; rc=$?
  else
    AO_NAIVE=$naive go test -tags breakfixture -count=1 -run "$1" ${PKG:-./pkg/engine} > $red 2>&1; rc=$?
  fi
  [ $rc != 0 ] && pass "rail $name: RED with AO_NAIVE=$naive ($kind $*): $(first_fail $red)" || fail "rail $name: GREEN with AO_NAIVE=$naive ($kind $*): the tests cannot see this rail"
  if [ "$kind" = suite ]; then
    AO_NAIVE= ENGD_BIN=bin/engd-break ci/engine/suite.sh "$@" > $ctl 2>&1; rc=$?
  else
    AO_NAIVE= go test -tags breakfixture -count=1 -run "$1" ${PKG:-./pkg/engine} > $ctl 2>&1; rc=$?
  fi
  [ $rc = 0 ] && pass "rail $name: control GREEN, same binary, switch off" || { fail "rail $name: control RED"; first_fail $ctl; }
}
rail claim         claim              suite a2
rail recover       recover            suite a1
rail refund        refund             suite a11
rail janitor       janitor            suite a12
rail inspect       inspect            suite a13
rail txtimeout     txtimeout          suite a3
rail reattach      reattach           suite t1d
rail slotlock      slotlock           suite a15
rail lease         lease              unit  'TestASlowStartIsOneAttemptNotThree'
rail owner         owner              unit  'TestALaunchThatFindsItsRunAdopted'
PKG=./ci/engine/gate rail skipgate skipgate unit 'TestAnOwnerGateTheEngineSkippedIsSeenByTheInvariantsAlone'
PKG=./pkg/launcher rail podmanbound podmanbound unit 'TestAHungPodmanCall'
finish
