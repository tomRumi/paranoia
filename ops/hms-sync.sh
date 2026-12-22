#!/usr/bin/env bash
# Mac -> box. Puts the source of harness-memory (hms) at the pin (HMS_COMMIT in ops/pins.txt) into /srv/ao_ci/hms/src, as `git archive` of that commit (never the working tree, so what is built is
# exactly the pin) plus a file COMMIT. The GitHub push of hms is the owner's call (D8): the box takes the source from the local checkout. Then `ci/box/run.sh memory-ci` builds it.
# HMS_REPO overrides the checkout (default ../harness-memory-service next to this repository).
set -euo pipefail; cd "$(dirname "$0")/.."; . ops/pins.txt; . ops/box-env.sh
repo=${HMS_REPO:-$(cd .. && pwd)/harness-memory-service}
[ "$(git -C "$repo" rev-parse "$HMS_COMMIT^{commit}")" = "$HMS_COMMIT" ] || { echo "hms-sync: $repo has no commit $HMS_COMMIT"; exit 1; }
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
git -C "$repo" archive "$HMS_COMMIT" | tar -x -C "$tmp"; printf '%s\n' "$HMS_COMMIT" > "$tmp/COMMIT"
ssh "$BOX_CI" 'mkdir -p /srv/ao_ci/hms/src'
rsync -a --delete -e ssh "$tmp/" "$BOX_CI:/srv/ao_ci/hms/src/"
echo "hms-sync: $HMS_COMMIT -> $BOX_CI:/srv/ao_ci/hms/src"
