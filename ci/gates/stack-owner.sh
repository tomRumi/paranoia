#!/usr/bin/env bash
# The shared test stack (pg, squid, fake, mcp, fakehost, wall, the run network, the images, playwright, hms) has ONE owner: ci/stack up|down, which runs ci/services.sh with STACK_OWNER=1. Slice-end
# 2026-11-11 was red four times because every item created it again (`ci/services.sh up`), under another lane. Two static rules, so a new item cannot bring the old way back:
#   1. no file but ci/services.sh creates, removes or recreates a shared container, the run network or the hms unit (podman run|create|rm, network create|rm, systemd-run ... aoci-hms);
#   2. the verbs that create or remove (ci/stack up|down) are called only by the owners of a run (ci/run.sh, ci/run-all, ci/box/*.sh, ci/harness-proof/prove-release.sh with PROVE_STACK_UP under
#      the box release's lock), by the tests of the stack itself, and by ops/gt.sh (a developer's loop, through the lock);
#      an item calls `ci/stack need`/`check`. ci/services.sh itself refuses up/down without STACK_OWNER=1 (proved by ci/harness-proof/P0f-stack-owner.sh, which is red when it does not).
# ci/harness-proof/P0f seen red on the old code (two ups changed 7 of 9 container ids).
set -euo pipefail; cd "$(dirname "$0")/../.."
strip() { sed -E 's/[[:space:]]+#[[:space:]].*$//'; }
sh='aoci-(pg|squid|fake|mcp|fakehost|wall-squid|wall-back2?|wall-llm)'
bad=$(grep -rnE "podman +(run|create|rm|container +rm|network +(create|rm))\b|systemd-run" ci ops --include='*.sh' --include='*.in' 2>/dev/null | grep -vE '^[^:]+:[0-9]+:[[:space:]]*#' | strip \
  | grep -E "podman +(run|create)\b.*--name +$sh\b|podman +(rm|container +rm)\b.*\b$sh\b|podman +network +(create|rm)\b.*\baoci-(run-net|wall-out)\b|systemd-run.*aoci-hms" | grep -vE '^ci/(services\.sh|gates/stack-owner\.sh):' || true)
[ -z "$bad" ] || { echo "stack-owner: a file other than ci/services.sh creates or removes a shared container:"; echo "$bad"; exit 1; }
callers=$(grep -rnE "ci/(stack|services\.sh) +(up|down)\b|STACK_OWNER=1" ci ops --include='*.sh' --include='*.in' --include='run-all' 2>/dev/null | grep -vE '^[^:]+:[0-9]+:[[:space:]]*#' | strip \
  | grep -vE '^ci/(stack|services\.sh|gates/stack-owner\.sh|run\.sh|run-all|box/[^:]+|features/ops/rig-proofs\.sh|harness-proof/(P0e-no-leak|P0f-stack-owner|P0g-stack-health|P0m-mcp-cert|P0-shared|shared-user|prove-release)\.sh|harness-proof/P0d-false-green\.sh):' \
  | grep -vE '^ops/gt\.sh:' || true)
[ -z "$callers" ] || { echo "stack-owner: ci/stack up|down is the owner's verb; an item attaches with ci/stack need:"; echo "$callers"; exit 1; }
# 3. nobody but ci/services.sh STARTS (or restarts) a shared container either. A container's supervisor, conmon, lives in the cgroup of the process that started it: started from an item, a unit test or a
#    root half it ends with the unit that runs it, and the container goes dead while podman still says "running" (aoci-wall-squid, slice-end 2026-11-12: started by TestWallSquidKilledFailsClosed, gone when
#    the slice unit ended). ci/services.sh starts them in a scope of its own; a test that stopped one asks the owner to start it again: ci/stack need <part>.
started=$(grep -rnE "podman[^a-zA-Z]+(start|restart|unpause)[^a-zA-Z].*\b$sh\b|podman\(t, \"(start|restart|unpause)\".*\b$sh\b" ci ops pkg cmd --include='*.sh' --include='*.in' --include='*.go' 2>/dev/null | grep -vE '^[^:]+:[0-9]+:[[:space:]]*(#|//)' | strip | grep -vE '^ci/(services\.sh|gates/stack-owner\.sh):' || true)
[ -z "$started" ] || { echo "stack-owner: a file other than ci/services.sh starts a shared container (its supervisor would live in the starter's cgroup and end with it); ask the owner: ci/stack need <part>:"; echo "$started"; exit 1; }
echo "stack-owner ok"
