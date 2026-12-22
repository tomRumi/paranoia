#!/usr/bin/env bash
# Fails on drift: the running app must be the commit of HEAD of this repo, clean, and it must run from root's release of that commit marked KIND=main (ops/release.sh).
# One source for "what is deployed": the release directory of the running commit (/usr/local/lib/paranoia/<commit>/RELEASE and KIND). The CI user's tree is not a deploy source, so it is not compared.
# Run from the Mac after a deploy (and by ops/slice-end.sh). Needs the tailnet (or an SSH tunnel to 8310).
set -uo pipefail; cd "$(dirname "$0")/.."; . ops/box-env.sh
head=$(git rev-parse HEAD); rc=0
[ -z "$(git status --porcelain --untracked-files=normal | grep -v ' REVISION$')" ] || { echo "DRIFT: working tree is dirty; commit first"; rc=1; }
live=$(curl -fsS -m 10 "http://$AO_HOST/healthz" | sed -n 's/.*"revision":"\([^"]*\)".*/\1/p')
rel=""; kind=""
case $live in *[!0-9a-f]*|'') ;; *) m=$(ssh "$BOX_CI" "cat /usr/local/lib/paranoia/$live/RELEASE /usr/local/lib/paranoia/$live/KIND" 2>/dev/null)
  rel=$(sed -n 's/^commit=//p' <<<"$m"); kind=$(sed -n 's/^KIND=//p' <<<"$m");; esac
echo "HEAD    $head"; echo "running $live"; echo "release ${rel:-none} ${kind:+KIND=$kind}"
[ "$live" = "$head" ] || { echo "DRIFT: the running app is not HEAD (release, deploy)"; rc=1; }
[ -n "$rel" ] && [ "$rel" = "$live" ] || { echo "DRIFT: no root release of the running commit under /usr/local/lib/paranoia (deploy through ops/release.sh)"; rc=1; }
[ "$kind" = main ] || { echo "DRIFT: the running release is not KIND=main"; rc=1; }
[ $rc = 0 ] && echo "revision-check: no drift"; exit $rc
