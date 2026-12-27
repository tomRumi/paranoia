#!/usr/bin/env bash
# ci/card-check.sh BASE : the one quick check of a card's branch (the job "quick" of .forgejo/workflows/smoke.yml): ci/quick.sh, then the Go tests of the packages the change since BASE
# touches and of their importers (ci/features/features.py packages). Needs AO_TEST_DSN and jq. A test that cannot run here is listed by name (ci/offbox/box-tests.txt); any other skip is red. Exit 1 when anything is red.
# Here: testdb ci/card-check.sh origin/main
set -uo pipefail; cd "$(dirname "$0")/.."
[ $# = 1 ] || { echo "usage: ci/card-check.sh BASE"; exit 2; }
rc=0
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
# the migration numbers are judged against the base the branch holds: what another card published since is settled by the update (ci/gates/migration-compat.sh)
MIGRATION_BASE=$(git merge-base HEAD "$1") MERGE_GATES_BASE="$1" ci/quick.sh >"$T/quick" 2>&1 || rc=1   # the scan judges the change since BASE, not since main
# tests call jq: without it they would fail or skip, and a change that touches none of them would not say so
command -v jq >/dev/null || { echo "RED      jq: not on the PATH (the card's job takes it out of IMG_JQ, ops/pins.txt)" >>"$T/quick"; rc=1; }
cat "$T/quick"
pkgs=$(python3 -I ci/features/features.py packages "$1") || exit 1
if [ -z "$pkgs" ]; then
  echo "tests: no Go package is touched"
else
  echo "tests: $pkgs"
  # shellcheck disable=SC2086
  go test -json -count=1 -timeout 40m $pkgs >"$T/json" 2>"$T/err" || rc=1
  OFFBOX_MIN_TESTS=0 python3 -I ci/offbox/summary.py ci/offbox/box-tests.txt <"$T/json" || rc=1
  [ $rc = 0 ] || tail -n 6 "$T/err" | cut -c1-150   # what go itself said outside the tests
fi
# again at the end: the end of this log is what the engineer is shown. The secret scan first, so that other red gates cannot push it out
red() { awk -v want="$1" '/^RED/{on=(($2 ~ /^secrets(:|$)/) == want); if(on)print; next} on && /^ /{print; next} {on=0}' "$T/quick"; }
{ red 1; red 0; } | head -n 18 | cut -c1-200
[ $rc = 0 ] && echo "card-check: green" || echo "card-check: RED"
exit $rc
