#!/usr/bin/env bash
# Code integrity (docs/factory-app-run/code-integrity.md section 2): the report of this round, a failure only for what grew past a limit, and the proof that it can fail.
set -euo pipefail
cd "$(dirname "$0")/../.."
ci/integrity.sh
ci/integrity.sh --selftest > /dev/null
echo "integrity selftest ok"
