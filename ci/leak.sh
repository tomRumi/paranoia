#!/usr/bin/env bash
# A run leaves no resource behind. ci/leak.sh count : the ao_ci user's podman volumes, containers and networks, on one line.
# ci/leak.sh compare "<count before>" "<count after>" : exit 1, in words, naming each kind that grew. Used by ci/run-all (last-run.json "leak") and by ci/harness-proof/P0e-no-leak.sh.
# Why volumes count: an image that declares VOLUME (the Postgres and squid images do) makes podman create an anonymous volume with every container, and `podman rm` keeps it unless it is told
# `-v`. Nothing else in a run owns a volume, so a volume that outlives the run is a leak. 1992 of them used up podman's 2048 locks and the next container failed to start (slice-end 2026-11-11).
set -uo pipefail; cd "$(dirname "$0")/.."
count() { echo "volumes=$(podman volume ls -q | wc -l) containers=$(podman ps -aq | wc -l) networks=$(podman network ls -q | wc -l)"; }
val() { echo " $1 " | tr ' ' '\n' | sed -n "s/^$2=//p"; }
case "${1:-}" in
  count) count;;
  compare) b=${2:?before}; a=${3:?after}; rc=0
    for k in volumes containers networks; do
      vb=$(val "$b" $k); va=$(val "$a" $k)
      if [ "${va:-0}" -gt "${vb:-0}" ]; then echo "LEAK: $k grew from $vb to $va: the run left $((va - vb)) behind (before: $b; after: $a)"; rc=1; fi
    done; exit $rc;;
  *) echo "usage: ci/leak.sh count | compare <before> <after>" >&2; exit 2;;
esac
