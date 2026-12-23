#!/usr/bin/env bash
# PAR-57, CI before the review: the tests of the engine steps, what an agent is told, both code hosts, the branch update, the workflows and the quick job's log comment. Run: testdb ci/ci-before-review.sh
set -uo pipefail
cd "$(dirname "$0")/.."
red=0
go test -count=1 ./ci/engine/gate -run 'RedCI|NobodyIs|EveryRed|CancelledCI|AConflictAt|Diverged|PublishBrings|CodeProjects|RefusedMerge' || red=1
go test -count=1 ./pkg/render ./pkg/gitsync ./pkg/graph ./pkg/connector ./ci/cardlog || red=1
[ $red = 0 ] && echo "ci-before-review: green" || { echo "ci-before-review: RED"; exit 1; }
