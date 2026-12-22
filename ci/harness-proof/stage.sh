#!/usr/bin/env bash
# Stage the two harness trees under /srv/ao_ci/data/harness/<name>/<version>/ for the CI box (the work is ops/harness-stage.sh, which deploy uses too).
set -euo pipefail
cd "$(dirname "$0")/../.."; . ci/lib.sh
[ -x bin/sockfwd ] || go build -o bin/sockfwd ./cmd/sockfwd
exec ops/harness-stage.sh /srv/ao_ci/data/harness
