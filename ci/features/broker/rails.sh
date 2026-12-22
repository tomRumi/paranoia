#!/usr/bin/env bash
# M2.2 acceptance on the CI instance: the broker (pkg/broker, pkg/secrets) against a real database with a stand-in OpenBao, a back-end MCP server built with the Go SDK, and a stand-in
# provider. The gateway table of S3 test 3b (batch, whitespace, case, deny by default), the write logged `sent` first, a lost write unknown and never repeated, the grant ending at its
# deadline, the six factory tools and their caps, /ready, the admin socket. Then the rails: each rule switched off must turn its test RED. The part that needs the REAL users and the
# real vault (ao_broker, the root-owned binary, the socket reached from ao_app's container and not from another user, ao serve without a token) is ci/box/M2.2.sh.
set -uo pipefail; cd "$(dirname "$0")/../../.."; . ci/lib.sh
export AO_TEST_DSN="host=$PGSOCK user=ao_ci dbname=postgres"
ci/stack need pg >/dev/null 2>&1
RAILS="gwclass sentlast retry runlive" ci/broker/breakbroker.sh 2>&1 | tee /srv/ao_ci/data/out-m22-rails.log | grep -E '^(PASS|FAIL|ITEM)' | sed 's/^/   /'
[ "${PIPESTATUS[0]}" = 0 ] && pass "the rails: each rule of the broker goes RED when switched off" || fail "rails"
. ops/pins.txt; export XDG_RUNTIME_DIR=/run/user/$(id -u)
go build -o bin/ ./cmd/... || { fail "build"; finish; }
ci/stack need pg images wall >/dev/null 2>&1
digest() { podman image inspect "$1" --format '{{index .RepoDigests 0}}'; }
export AO_WALL=1 AO_REQUIRE_WALL=1 AO_WALL_DIR=/srv/ao_ci/data/wall AO_WALL_ENV_IMAGE=$(digest localhost/aoci-env:1) AO_WALL_FAKE=$PWD/harness/fake AO_WALL_PROBE=$PWD/ci/wall/probe AO_WALL_STACK=$PWD/ci/stack AO_WALL_PY_IMAGE=$IMG_PY AO_WALL_REAL_HOST=real.example
# merged from the old readiness item: the rails of agentfs, the launcher's reads, the run environment and the workdir mode
RAILS="runenvall resultraw romode noroot blocking anyfile" ci/broker/breakbroker.sh 2>&1 | tee /srv/ao_ci/data/out-m24-rails.log | grep -E '^(PASS|FAIL|ITEM)' | sed 's/^/   /'
[ "${PIPESTATUS[0]}" = 0 ] && pass "the rails: the rules of agentfs, the launcher's reads, the run environment and the workdir mode go RED when switched off" || fail "rails"
out=$(ci/broker/mutants.py 2>&1); echo "$out" | sed 's/^/      /'
echo "$out" | grep -q 'every mutant was noticed' && pass "the secret and credential rules: each rule broken in a scratch copy turns its test RED (ci/broker/mutants.py)" || fail "a secret or credential rule can be broken and the tests stay green"
finish
