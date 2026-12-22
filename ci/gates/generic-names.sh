#!/usr/bin/env bash
# ci/generic-names.sh as a gate: reviews and builders run ci/gates/*.sh, so a check that sits only in ci/checks.sh goes red unseen.
set -euo pipefail; exec "$(dirname "$0")/../generic-names.sh"
