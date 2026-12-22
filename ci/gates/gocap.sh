#!/usr/bin/env bash
# The shared Go cache (/srv/ao_ci/gocache) is capped in ONE place, gocap in ci/lib.sh. Both callers that use the shared cache take it before they take the lock: ci/chain.sh and ci/modtest.sh.
# 27 Nov 2026: modtest.sh never capped it, the cache grew to 20 GB and /srv fell under the 27 GB the merge gate needs (ci/merge-gates.sh disk_guard). This gate runs gocap on a temp cache
# (thresholds lowered by GOCAP_MAX_MB / GOCAP_MIN_FREE_MB): over the size it is cleaned, under it and with room on the disk it is left, and both callers call it.
set -euo pipefail; cd "$(dirname "$0")/../.."
. ci/lib.sh
declare -F gocap >/dev/null || { echo "gocap: ci/lib.sh has no gocap"; exit 1; }
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT; export GOCACHE=$T/cache
fill() { rm -rf "$GOCACHE"; mkdir -p "$GOCACHE/ab"; head -c 3000000 /dev/zero > "$GOCACHE/ab/entry-d"; }
fill; out=$(GOCAP_MAX_MB=1 GOCAP_MIN_FREE_MB=0 gocap) || { echo "gocap: failed: $out"; exit 1; }
[ ! -e "$GOCACHE/ab/entry-d" ] && grep -q 'go cache cleaned' <<<"$out" || { echo "gocap: a cache over the size cap was not cleaned: $out"; exit 1; }
fill; out=$(GOCAP_MAX_MB=100 GOCAP_MIN_FREE_MB=0 gocap) || { echo "gocap: failed: $out"; exit 1; }
[ -e "$GOCACHE/ab/entry-d" ] && [ -z "$out" ] || { echo "gocap: a cache under the cap was cleaned: $out"; exit 1; }
fill; out=$(GOCAP_MAX_MB=100000 GOCAP_MIN_FREE_MB=999999999 gocap) || { echo "gocap: failed: $out"; exit 1; }
[ ! -e "$GOCACHE/ab/entry-d" ] || { echo "gocap: a disk without room was not cleaned: $out"; exit 1; }
for f in ci/chain.sh ci/modtest.sh; do grep -qE '^[^#]*\bgocap\b' "$f" || { echo "gocap: $f never calls gocap"; exit 1; }; done
# modtest takes the cap before it takes the lock
awk '/gocap/ && !g {g=NR} /ci\/lock\.sh/ && !l {l=NR} END {exit !(g && l && g < l)}' ci/modtest.sh || { echo "gocap: ci/modtest.sh does not call gocap before ci/lock.sh"; exit 1; }
echo "gocap ok"
