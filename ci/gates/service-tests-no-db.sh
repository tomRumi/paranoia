#!/usr/bin/env bash
# Design v3 M3 exit (§7): the domain and service tests run with no database, in seconds. So no test of pkg/domain or pkg/service may reach Postgres (pgx, pkg/store, its dbtest),
# and `go test ./pkg/domain/... ./pkg/service/...` with no AO_TEST_DSN passes within LIMIT seconds (default 60).
# Shown able to fail: the dependency check is first applied to pkg/store, whose tests do reach the database.
set -euo pipefail; cd "$(dirname "$0")/../.."
PKGS=(./pkg/domain/... ./pkg/service/...); LIMIT=${LIMIT:-60}
DB_RE='^(github.com/jackc/pgx/v5|agent_orchestrator/pkg/store|agent_orchestrator/pkg/store/dbtest)$'
reach() { go list -test -deps "$@" | grep -E "$DB_RE" | sort -u || true; }
[ -n "$(reach ./pkg/store)" ] || { echo "service-tests-no-db: the gate is broken (pkg/store's tests do not reach the database by its check)"; exit 1; }
out=$(reach "${PKGS[@]}")
[ -z "$out" ] || { echo "$out"; echo "service-tests-no-db: these domain or service tests reach the database; use memfake"; exit 1; }
t0=$(date +%s)
env -u AO_TEST_DSN timeout "$LIMIT" go test -count=1 "${PKGS[@]}" >/dev/null || { echo "service-tests-no-db: go test ${PKGS[*]} with no AO_TEST_DSN failed or took over ${LIMIT}s"; exit 1; }
echo "service-tests-no-db ok ($(( $(date +%s) - t0 ))s, no database)"
