#!/usr/bin/env bash
# ops/version.sh [commit] : the human version of a commit (default HEAD), as the footer and /healthz show it: major.minor from the file VERSION (set by people), and the patch, the
# count of first-parent commits after the last one that changed VERSION. Nobody bumps it, and the same commit always gets the same version. Needs the history (ops/release.sh runs it).
# The rule (the owner, 2026-12-23; docs/testing.md, "Versions"): the third number counts merges that change one module; a merge that changes several raises the minor (VERSION, in the same pull
# request; ci/gates/version-fits.sh asks for it); a new major brings new features. 2.0 = release 1, 2.1 = the deputy-owner acts through the service gateway, 2.2 = working with the deputy-owner.
set -euo pipefail; cd "$(dirname "$0")/.."
rev=$(git rev-parse "${1:-HEAD}^{commit}")
# a commit from before VERSION (a rollback released again) is 0.0.<its first-parent count>: still one answer per commit
git cat-file -e "$rev:VERSION" 2>/dev/null || { echo "0.0.$(git rev-list --first-parent --count "$rev")"; exit 0; }
mm=$(git show "$rev:VERSION" | tr -d '[:space:]')
[[ $mm =~ ^[0-9]+\.[0-9]+$ ]] || { echo "version: VERSION at $rev is '$mm', not major.minor" >&2; exit 1; }
# a release tag vX.Y.Z on the commit is its version: the copy on GitHub holds one commit per release, where counting commits gives another number than the release's. A tag that
# disagrees with VERSION's major.minor stops the build.
tag=$(git tag --points-at "$rev" | { grep -xE 'v[0-9]+\.[0-9]+\.[0-9]+' || true; } | sort -V | tail -n 1)
if [ -n "$tag" ]; then
  [ "v$mm" = "${tag%.*}" ] || { echo "version: commit $rev is tagged $tag, but its file VERSION says $mm: the release's tag and VERSION must agree" >&2; exit 1; }
  echo "${tag#v}"; exit 0
fi
set=$(git log --first-parent -1 --format=%H "$rev" -- VERSION)
echo "$mm.$(git rev-list --first-parent --count "$set..$rev")"
