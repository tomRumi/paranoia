#!/usr/bin/env bash
# Every alert cause says whether it wakes the deputy-owner (PAR-198). The test reads every Go file, so only a gate that runs on every change sees a new cause wherever it is raised.
set -euo pipefail; cd "$(dirname "$0")/../.."
go test -count=1 -run '^TestEveryCauseSaysWhetherItWakes$' ./pkg/deputy/looks
