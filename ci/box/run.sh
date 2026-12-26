#!/usr/bin/env bash
# ci/box/run.sh <item> [args...] : run ci/box/<item>.sh as root on the box (items whose proof needs the real users, Postgres, OpenBao, or real model keys).
# Holds root's CI lock and, through the CI user, that user's (ci/lock.sh): a second run, or a CI run, waits in words, or refuses. The scripts inside need no flock of their own.
# What root runs is the release's: its ci/box/<item>.sh and ops/pins.txt are sourced there (REL); only the three header values travel from this Mac.
# CI_MAX: none is set here. No duration of a root half is recorded anywhere (the root journal is not readable by ao_ci, the logs carry no time), so it keeps lock.sh's 3h fallback until one is measured.
# From the Mac (the box's ssh names and the sudo password's variable: ops/box-env.sh; the password is never printed) after ops/sync.sh. Output is the evidence. Extra args reach the script as $PROOFS; REL and SRC name root's release and the CI tree;
# AO_CONFIG_DIR (optional) names the box's read-only checkout of the owner's config repository, which the halves for the owner's project read (ci/owner.sh).
set -euo pipefail; cd "$(dirname "$0")/../.."; . ops/box-env.sh
item=${1:?usage: ci/box/run.sh <item|all> [args]}; shift || true
case $item in *[!A-Za-z0-9._-]*) echo "run: '$item' is not an item name"; exit 2;; esac
if [ "$item" = all ]; then   # every root half, in item order. P6 (Max) is left out on purpose and said so.
  rc=0; for f in $(ls ci/box/M[0-9].[0-9].sh | sort -V); do i=$(basename "$f" .sh); a=""
    case $i in
      M0.6) a="P1 P2 P3 P3c P3b P4 P5 P7 P8";;
      M3.1|M3.3|M5.5|M5.6) continue;;   # real-model halves that a person starts (below)
      M3.2) a="claude";;      # T-RO with three real Haiku runs on the Max
    esac
    echo "######## ci/box/run.sh $i $a"; "$0" $i $a || rc=1; done
  echo "NOT RUN: M0.6 proof P6 (the Claude CLI on Max uses the owner's Max account; a person starts it: ci/box/run.sh M0.6 P6)"
  echo "NOT RUN: M5.5 (six real tester runs on the Max: ci/box/run.sh M5.5) and M5.6 (the no-op probe on the deployed instance with the owner's own agents: ci/box/run.sh M5.6)"
  echo "NOT RUN: M3.1 (the bench: 27 real-model runs on the Max and a free OpenRouter route; ci/box/run.sh M3.1), M3.3 (the free OpenRouter route by Config alone; the day's free allowance decides)"; exit $rc
fi
ops/sync.sh   # the CI user's tree (SRC), for the parts a root half runs as ao_ci (REVISION says which)
[ -n "$SUDO_PASS" ] || { echo "$BOX_SUDO_VAR (ops/box-env.sh) is not set"; exit 1; }
rel=$(ops/release.sh)   # root's tree (REL): HEAD's commit, root-owned, built by root. Root runs, sources and installs only from it, never from SRC (LLD 3.2); commit what a root half needs
{ printf '%s\n' "$SUDO_PASS"; printf 'PROOFS=%q REL=%s SRC=/srv/ao_ci/src AO_CONFIG_DIR=%q\n' "$*" "$rel" "${AO_CONFIG_DIR:-}"
  printf '[ -f "$REL/ci/box/%s.sh" ] || { echo "run: the release $REL has no ci/box/%s.sh (commit it)"; exit 2; }; . "$REL/ops/pins.txt"; . "$REL/ci/box/%s.sh"\n' "$item" "$item" "$item"
} | ssh "$BOX_ADMIN" "sudo -S -p '' env CI_JOB=box/$item $rel/ci/lock.sh bash -s"
