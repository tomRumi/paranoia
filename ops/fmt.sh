#!/usr/bin/env bash
# The Mac has no Go: gofmt this working tree on the box and bring back only the files gofmt changed. As the box's admin user with root's Go, in a scratch directory (ops/admin-go.sh),
# never in or from the CI user's tree. Uncommitted edits are what is formatted, so nothing is lost.
set -euo pipefail; cd "$(dirname "$0")/.."; . ops/admin-go.sh
admin_go 'l=$(gofmt -l cmd pkg web ci migrations harness 2>/dev/null || true); [ -z "$l" ] || gofmt -w $l; for f in $l; do echo "formatted: $f" >&2; done; printf "%s\n" $l | sed "/^$/d" | tar -cf - -T -' | tar -x -C .
