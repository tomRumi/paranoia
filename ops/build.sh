#!/usr/bin/env bash
# ops/build.sh <tree> : root's build of a release tree (LLD 3.2; ops/release-recv.sh calls it, ci/box/M0.2.sh builds its older binary with it). Every command of the tree (ao, ao-broker, ...) goes to <tree>/bin, and the
# memory service, when the release carries its source (hms-src/), to <tree>/bin/hms. Nothing of ao_ci is used: the Go is root's own, /usr/local/lib/paranoia/go, at the pin in the tree's
# ops/pins.txt (fetched and checked against GO_SHA256 when it is missing or another version), with root's own caches beside it. The product builds offline from vendor/ (GOPROXY=off); hms has
# no vendor/, so its modules come from the Go proxy, checked against its go.sum and the checksum database. -trimpath and the flags of ci/checks.sh: the CI user's build of the same commit can
# come out byte-identical (ops/release.sh says whether it does). -buildid= (no build id, which hashes the -X strings even into a binary that has none of those variables): a command
# whose source did not change is the same bytes in the next release, so ops/deploy.sh restarts the egress proxy only when its helper really changed (ops/squid/refresh.sh).
#   ops/build.sh --go      only root's Go at the pin (ops/box.sh, the dev-box layer on a box whose releases came prebuilt)
# BUILD_HOME (default /usr/local/lib/paranoia): where the Go and the caches live. ops/release-build.sh sets it to the build user's own directory, so a release with prebuilt binaries
# is built on the build box without root.
set -euo pipefail; umask 022
B=${BUILD_HOME:-/usr/local/lib/paranoia}; G=$B/go
if [ "${1:-}" = --go ]; then T=$(cd "$(dirname "$0")/.." && pwd); else T=$(cd "${1:?usage: ops/build.sh <tree> | ops/build.sh --go}" && pwd); fi
. "$T/ops/pins.txt"
if ! { [ -x $G/bin/go ] && grep -q "go$GO_VERSION " < <($G/bin/go version); }; then
  tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
  curl -4 -fsSL "https://go.dev/dl/go$GO_VERSION.linux-amd64.tar.gz" -o "$tmp/go.tgz"
  echo "$GO_SHA256  $tmp/go.tgz" | sha256sum -c - >/dev/null || { echo "build: the Go tarball's sha256 is not GO_SHA256 of ops/pins.txt; nothing installed"; exit 1; }
  install -d -m 0755 "$B"; tar -C "$tmp" --no-same-owner --no-same-permissions -xzf "$tmp/go.tgz"; rm -rf $G; mv "$tmp/go" $G
fi
[ "${1:-}" != --go ] || { echo "build: Go $($G/bin/go version | cut -d' ' -f3) in $G"; exit 0; }
H=/root; [ -z "${BUILD_HOME:-}" ] || H=$B   # a build user's own build has its own HOME
e=(env -i PATH=$G/bin:/usr/bin:/bin HOME=$H GOCACHE=$B/gocache GOMODCACHE=$B/gomod GOPATH=$B/gopath CGO_ENABLED=0 GOTOOLCHAIN=local)
(cd "$T" && "${e[@]}" GOFLAGS=-mod=vendor GOPROXY=off go build -trimpath -ldflags "-buildid= -X main.revision=$(cat REVISION) -X main.version=$(cat RELEASE_VERSION 2>/dev/null) -X main.released=$(cat RELEASED 2>/dev/null)" -o bin/ ./cmd/...)
[ ! -d "$T/hms-src" ] || (cd "$T/hms-src" && "${e[@]}" GOFLAGS=-mod=readonly GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org go build -trimpath -o "$T/bin/hms" ./cmd/harness-memory)
echo "build: $(ls "$T/bin" | tr '\n' ' ')with $($G/bin/go version | cut -d' ' -f3)"
