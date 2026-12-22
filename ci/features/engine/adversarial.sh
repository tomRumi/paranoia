#!/usr/bin/env bash
# M1.2 acceptance: the tick engine with its guard rails. Unit tests on a real database with a fake launcher; the fake harness's contract test; the adversarial suite A1-A9 and S5b's tests
# with real podman containers; and A10, the proof that the suite fails when a guard rail is switched off. The suite is a permanent gate: ci/run-all runs this item every night.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
ci/stack need pg >/dev/null
# the pkg/engine unit tests are fast's (go test ./...); not run twice here
expect_ok "harness contract: the fake harness, every verb, in a real container" ci/harness-contract/run.sh harness/fake
if [ "${RUNALL_FORM:-full}" = slice ]; then   # the slice form of ci/run-all leaves the two heaviest gates of this item to the full form (the nightly) and to a hand run; they are not dropped
  echo "      moved to the nightly (ci/run-all full): the adversarial suite (ci/engine/suite.sh) and the guard-rail break test (ci/engine/breakfix.sh); run them by hand with: ci/engine/suite.sh; ci/engine/breakfix.sh"
else
ci/engine/suite.sh 2>&1 | tee /srv/ao_ci/data/out-m12-suite.log | grep -E '^(==|PASS|FAIL|ITEM)|^      WORKERS' | sed 's/^/   /'
[ "${PIPESTATUS[0]}" = 0 ] && pass "adversarial suite (T1a-T10, A1-A9): every check green" || fail "adversarial suite"
ci/engine/breakfix.sh 2>&1 | tee /srv/ao_ci/data/out-m12-breakfix.log | grep -E '^(PASS|FAIL|ITEM)' | sed 's/^/   /'
[ "${PIPESTATUS[0]}" = 0 ] && pass "A10: the suite goes red when a guard rail is switched off, green when it is not" || fail "A10 breakfixture"
fi
echo "      suite wall time and line counts: engine $(cat pkg/engine/*.go | wc -l) lines, suite $(cat ci/engine/suite.sh ci/engine/lib.sh ci/engine/breakfix.sh ci/engine/engd/main.go | wc -l) lines"
finish
