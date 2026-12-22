#!/usr/bin/env bash
# M6.1 Connector contract (backlog Slice 6; design 4.6). The product ships the contract (pkg/connector), a contract test (ci/connector-contract) and the fake connector (seed/connectors/fake).
#   - ci/connector-contract on the fake, every verb, and the same test red on four ways to misbehave
#   - runner: timeout, exit codes, answers checked against the contract, secrets only to the connector process, run only from a root-owned path (pkg/connector tests)
#   - the broker's admin socket runs the project's connector with the secrets its config names, and refuses another project's secret (pkg/broker)
#   - a project with a publish graph and a connector without effect_check cannot bind, refused with words (cmd/ao, on the REAL manifest of the fake)
#   - the rules above broken in a scratch copy turn a test red (ci/broker/mutants.py, the connector ones)
# The root half (the path owned by root, run as ao_broker) is ci/box/M6.1.sh.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
ci/stack need pg >/dev/null 2>&1
go build -o bin/ ./cmd/... || { fail "build"; finish; }
expect_ok "ci/connector-contract (the fake, every verb; the controls go red)" ci/connector-contract
ids=$(python3 - <<'PY'
import re
print(' '.join(re.findall(r"\('(connector-[a-z-]+)'", open('ci/broker/mutants.py').read())))
PY
)
out=$(ci/broker/mutants.py $ids 2>&1); echo "$out" | sed 's/^/      /'
echo "$out" | grep -q 'every mutant was noticed' && pass "each connector rule broken in a scratch copy turns its test RED ($ids)" || fail "a connector rule can be broken and the tests stay green"
finish
