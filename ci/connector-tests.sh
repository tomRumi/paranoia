#!/usr/bin/env bash
# Each connector's own offline tests (connectors/<name>/test-*.py, stand-ins for the target, no network beyond 127.0.0.1): Paranoia's and, with a checkout of the config repository (AO_CONFIG_DIR),
# the owner's; one that fails fails the run. The one definition, run by ci/checks.sh and by a chain's g-connector-tests step (ci/features/features.py steps).
set -uo pipefail; shopt -s nullglob; cd "$(dirname "$0")/.."
n=0; for t in connectors/*/test-*.py ${AO_CONFIG_DIR:+"$AO_CONFIG_DIR"/connectors/*/test-*.py}; do python3 -I "$t" || { echo "connector test $t FAILED"; exit 1; }; n=$((n+1)); done
echo "connector tests ok ($n)$([ -n "${AO_CONFIG_DIR:-}" ] || echo ": no owner config here (AO_CONFIG_DIR is not set), so the owner's connectors were not tested")"
