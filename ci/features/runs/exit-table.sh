#!/usr/bin/env bash
# M2.3 acceptance: the fake contract harness passes its contract, every row of the exit table (T-EXIT) and production tests 1, 2, 9 and 10 run through the REAL launcher (own
# --internal network per run, design 6.2 flags) and the REAL broker (a per-run socket, a factory tool call in every run), with no model call and no provider.
# (Test 9, the absolute deadline, is gone: a run has no deadline, only the no-progress rule.)
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
go build -o bin/ ./cmd/... && go build -o bin/engd ./ci/engine/engd || { fail "build"; finish; }
expect_ok "harness contract: the fake harness, every verb, including ready without a broker" ci/harness-contract/run.sh harness/fake
for t in t_exit t_verdict t_rerun t_ready t_janitor t01 t02 t10; do
  out=/srv/ao_ci/data/out-m23-$t.log
  ci/prod/$t.sh > $out 2>&1; rc=$?
  grep -E '^(==|PASS|FAIL|NOT RUN)' $out | sed 's/^/   /'
  [ $rc = 0 ] && pass "ci/prod/$t.sh: every check green" || fail "ci/prod/$t.sh ($rc)"
done
finish
