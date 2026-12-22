#!/usr/bin/env bash
# Run when ci/allowed-deps.txt or go.mod changes: go mod tidy + vendor of this working tree, then vendor/, go.mod and go.sum back. On the box as its admin user with root's Go, in a scratch
# directory (ops/admin-go.sh), never in or from the CI user's tree. Modules come from their origins (GOPROXY=direct), checked against the checksum database.
set -euo pipefail; cd "$(dirname "$0")/.."; . ops/admin-go.sh
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
admin_go 'GOFLAGS=-mod=mod GOPROXY=direct GOSUMDB=sum.golang.org go mod tidy >&2 && GOFLAGS= go mod vendor >&2 && tar -cf - vendor go.mod go.sum' | tar -x -C "$t"
[ -f "$t/go.mod" ] && [ -d "$t/vendor" ] || { echo "vendor: nothing came back; this checkout is unchanged"; exit 1; }
rsync -a --delete "$t/vendor/" ./vendor/; cp "$t/go.mod" "$t/go.sum" ./
echo "vendor: vendor/, go.mod and go.sum from the box's admin scratch build"
