#!/usr/bin/env bash
# Every check that needs no item: lint, vet, policy checks, unit tests, build, permanent gates. Runs in the repo it sits in.
set -euo pipefail; shopt -s nullglob
cd "$(dirname "$0")/.."
export PATH=/usr/local/lib/paranoia/go/bin:$PATH GOPATH=/srv/ao_ci/gopath GOFLAGS=-mod=vendor GOPROXY=off CGO_ENABLED=0 GOCACHE=${GOCACHE:-/srv/ao_ci/gocache}
dirs=(); for d in cmd pkg web migrations harness; do [ -d "$d" ] && dirs+=("$d"); done
out=$(gofmt -l "${dirs[@]}" 2>&1 || true); [ -z "$out" ] || { echo "gofmt:"; echo "$out"; exit 1; }
go vet ./...
# tests that need a database get their own databases on the CI Postgres; a missing database is a failure, never a skip
ci/stack need pg >/dev/null
export AO_TEST_DSN="host=/srv/ao_ci/data/pgsock user=ao_ci dbname=postgres"
# the skills take-back and the workspace (gitsync) tests run in a container with git: the CI user's tool image, required (a missing image fails them, never a skip)
export AO_TEST_GIT_IMAGE=localhost/ao-tools-build:1 AO_REQUIRE_GIT_IMAGE=1
# -timeout: go's default of 10 minutes is a number nobody chose; the engine gate package (move table, walk) takes 5 to 15 minutes depending on what else the box runs (893 s measured beside a run-all), and a clean copy under M0.1 died at the default
go test -timeout 40m ./...
go build -trimpath -ldflags "-buildid= -X main.revision=$(cat REVISION 2>/dev/null || echo unknown)" -o bin/ ./cmd/...   # the flags of root's build (ops/build.sh) but its version and day, which only a release has: the binaries differ by those strings
go build -o bin/engd ./ci/engine/engd   # the test driver of the adversarial suite (test code, never deployed)
for t in ci/gates/*.sh; do "$t"; done
ci/connector-tests.sh
echo "CHECKS OK"
