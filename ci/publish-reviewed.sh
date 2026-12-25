#!/usr/bin/env bash
# PAR-174: Publish merges only what was reviewed and tested; the Live check runs only with a site. Run: testdb ci/publish-reviewed.sh
set -uo pipefail
cd "$(dirname "$0")/.."
red=0
go test -count=1 ./ci/engine/gate -run 'PushedAfter|BetweenTheLook|PublishesWithoutAnother|OnlyWithASite|RealCommit|UnjudgedHead|OwnersWord|UnknownPublishMarkedDone|AnOldPage' || red=1
go test -count=1 ./pkg/gitsync -run 'Unseen|ReadOnlyPrepare' || red=1
go test -count=1 ./pkg/render -run Unseen || red=1
go test -count=1 ./pkg/connector ./pkg/graph || red=1
[ $red = 0 ] && echo "publish-reviewed: green" || { echo "publish-reviewed: RED"; exit 1; }
