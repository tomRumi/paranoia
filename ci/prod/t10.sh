#!/usr/bin/env bash
# Production test 10 on the walled launcher: duplicate events (six parallel starts of one card, two engines, double Approve, a stale Approve): one run, one container, one network.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh; . ci/prod/walls-stack.sh; . ci/prod/lib.sh
t10
echo "== T10 (walls) extra: one network per run, never two"
nets=$(podman network ls --format '{{.Name}}' | grep -c '^aonet-ao-' || true)
[ "$nets" = 0 ] && pass "no run network is left behind after the scenario" || fail "$nets run networks left"
finish
