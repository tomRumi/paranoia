#!/usr/bin/env bash
# ci/engine/freeze.sh <name> : copy the tree to /srv/ao_ci/frozen/<name>-<revision>/ and print that path. A long run (the 100,000-step walk, the soak) runs from its own
# frozen copy, never from /srv/ao_ci/src: another worker syncs into src with rsync --delete at any time.
set -euo pipefail; cd "$(dirname "$0")/../.."
rev=$(cat REVISION 2>/dev/null | cut -c1-12 || echo none); [ -n "$rev" ] || rev=none
dst=/srv/ao_ci/frozen/$1-$rev
mkdir -p /srv/ao_ci/frozen
rm -rf "$dst"; mkdir -p "$dst"
tar --exclude=.git --exclude=./bin -cf - . | tar -xf - -C "$dst"
echo "$dst"
