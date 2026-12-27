#!/usr/bin/env bash
# PAR-232: the daily memory curation against the REAL memory service (hms at the pin): the deputy-owner's verify/retire and the merge through the service's own `curate -pending/-submit`, run by the
# helper script the broker asks (ops/memory/ao-hms-curate); what a curation run may call; the record of who verified; the page. On the CI box: bash ci/features/memory/memory-curate.sh
# Elsewhere:  AO_TEST_HMS_BIN=/usr/local/bin/hms testdb bash ci/features/memory/memory-curate.sh
set -uo pipefail; cd "$(dirname "$0")/../../.."
[ -w /srv/ao_ci ] || export AO_JOB_GOCACHE=${AO_JOB_GOCACHE:-$(go env GOCACHE)}   # off the CI box its cache is not there
. ci/lib.sh
if [ -z "${AO_TEST_DSN:-}" ] || [ -z "${AO_TEST_HMS_BIN:-}" ]; then
  ci/stack need pg hms >/dev/null 2>&1
  export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres" AO_TEST_HMS_BIN=/srv/ao_ci/hms/bin/hms
fi
export AO_REQUIRE_MEMORY=1
tests='TestAKeptProjectNoteIsPassedOnToBeVerified TestDeleteForgetsWhatTheCurationRunsHeld TestAnAnswerRestsOnlyOnWhatTheOwnerVerified TestTheMemoryIsCuratedByTheServicesOwnCommands TestAPageSubmittedOutsideTheServiceIsFoundByVector TestACurationRunIsGrantedItsStepsToolAlone TestTheCurationToolsServeACurationRunAlone TestTheDownLinesOfMemoryCurationRunAndKeepTheRecord TestADutyRunsInPlaceOfATurn TestADutyIsStoredOnceAndKeepsItsText TestThePageSaysWhoVerifiedAndTheOwnerCanStopAMergedNote'
rc=0
out=$(go test -count=1 -v ./pkg/deputy/curate 2>&1) || rc=1
out+=$'\n'$(go test -count=1 -v -run "^($(echo $tests | tr ' ' '|'))\$" ./pkg/broker ./pkg/deputy/tools ./pkg/schedule ./pkg/store ./web/screens/memory ./pkg/provision ./pkg/deputy/notes 2>&1) || rc=1
grep -E '^(--- |ok|FAIL)' <<<"$out" | sed 's/^/      /'
[ "$rc" = 0 ] && pass "the curation tests are green ($(grep -c '^--- PASS' <<<"$out") tests)" || { fail "tests"; grep -vE '^(=== |--- PASS|PASS|ok)' <<<"$out" | tail -n 30; }
for t in $tests; do grep -q -- "--- PASS: $t" <<<"$out" && pass "$t" || fail "$t did not pass or did not run"; done
finish
