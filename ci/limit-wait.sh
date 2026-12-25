#!/usr/bin/env bash
# PAR-187: cards wait out the model's usage limit and go on by themselves. Runs the tests of the whole chain (no podman, no model): the harness reads the limit texts, the engine holds
# the provider and keeps handed-in results, one notice per provider, chat and the deputy's checks hold too. Needs jq. Run: testdb ci/limit-wait.sh
set -euo pipefail
cd "$(dirname "$0")/.."
[ -n "${AO_TEST_DSN:-}" ] || { echo "no database: run it as  testdb ci/limit-wait.sh" >&2; exit 2; }
go test -count=1 ./cmd/ao -run 'ModelLimit|ReportOfALimit|MakesNoLimit'
go test -count=1 ./pkg/hold
go test -count=1 ./pkg/store -run 'LiftsTheProvidersHold'
go test -count=1 ./pkg/engine -run 'ALimitWith|AHeldCard|AHoldWithout|AHandedIn|ExitTable|AnOpenQuestion'
go test -count=1 ./pkg/ops -run 'OneNoticePerHeld|EveryCause'
go test -count=1 ./pkg/chat -run 'MeetsTheLimit'
go test -count=1 ./pkg/deputy -run 'WaitsOutTheProviders'
echo "limit wait: ok"
