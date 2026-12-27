#!/usr/bin/env bash
# ops/public-copy.sh <release tar> <empty dir> [commit] : the tree of a commit, plus the harness proofs our CI made for it, ready to be the one commit of the published repository.
# <release tar> is the paranoia-<commit>.tar that `ops/release-build.sh --prove <out dir> [commit]` made (its .meta stays beside it). commit: default the tip of MAIN_REF (as ops/release-build.sh finds it).
# A harness proof is keyed by the hash of the harness tree's exact bytes, and the staged trees are the same on every build machine (pinned downloads, normalised modes), so a published
# copy of the source can carry the proofs: this writes the commit's tree (git archive) and, as harness/PROOFS.json, the harness-trees/PROOFS.json of that release. A clone of that copy then
# builds with `ops/release-build.sh <out dir>` and no --prove (the commit's own harness/PROOFS.json, every tree held to it by ci/gates/harness-proof-matches.sh). The file is NOT on private main.
# Refused, with nothing written: a release of another commit (REVISION in the tar, REV in the .meta), one that is not KIND=main, one whose .meta does not describe this tar, one that lacks a
# passing proof of exactly the bytes of any tree it carries (the gate is run on the release's own harness-trees/ and bin/ao), a directory that is not empty (a missing one is made).
# Then the copy's own ci/gates/secrets.sh and ci/gates/private-values.sh run on it, from the copy (no .git needed: secrets.sh gets a scratch git directory, private-values.sh walks the files).
# secrets.sh needs gitleaks at the pin of ops/pins.txt (GITLEAKS, or /usr/local/lib/paranoia/gitleaks); where it is not there it is said NOT RUN. A gate that finds something empties the directory again.
# It makes no commit and pushes nothing. RESULT lines on stdout, the rest on stderr.
set -euo pipefail; WD=$PWD; cd "$(dirname "$0")/.."   # WD: relative paths are the caller's
tar=${1:?usage: ops/public-copy.sh <release tar> <empty dir> [commit]}; dest=${2:?usage: ops/public-copy.sh <release tar> <empty dir> [commit]}
case $tar in /*) ;; *) tar=$WD/$tar;; esac; case $dest in /*) ;; *) dest=$WD/$dest;; esac
die() { echo "public-copy: REFUSED: $*; nothing was written" >&2; exit 1; }
if [ -z "${MAIN_REF:-}" ]; then   # as ops/release-build.sh
  for r in refs/remotes/forgejo/main refs/remotes/origin/main; do git rev-parse -q --verify "$r^{commit}" >/dev/null && { MAIN_REF=$r; break; }; done
  [ -n "${MAIN_REF:-}" ] || [ -n "${3:-}" ] || { echo "public-copy: no refs/remotes/forgejo/main and no refs/remotes/origin/main here: give the commit, or set MAIN_REF" >&2; exit 1; }
fi
rev=$(git rev-parse "${3:-$MAIN_REF}^{commit}")
[ -f "$tar" ] || die "$tar is not a file"
meta=${tar%.tar}.meta; [ -f "$meta" ] || die "$meta is missing: it says which commit the release is of and whether it is KIND=main"
kind=$(sed -n 's/.*\bKIND=\([^ ]*\).*/\1/p' "$meta"); mrev=$(sed -n 's/.*\bREV=\([^ ]*\).*/\1/p' "$meta"); msha=$(sed -n 's/.*\bSHA=\([^ ]*\).*/\1/p' "$meta")
[ "$kind" = main ] || die "the release is KIND=${kind:-none}, not main: build it from a commit on the first-parent line of main (MAIN_REF)"
[ "$msha" = "$(sha256sum "$tar" | cut -d' ' -f1)" ] || die "$meta does not describe $tar (its SHA is another file's)"
trev=$(tar -xOf "$tar" ./REVISION 2>/dev/null || true)
[ "$trev" = "$rev" ] && [ "$mrev" = "$rev" ] || die "the release is of commit ${trev:-unknown} (meta: ${mrev:-unknown}), not of $rev"
[ ! -L "$dest" ] || die "$dest is a link: name the directory itself"
if [ -e "$dest" ]; then [ -d "$dest" ] && [ -z "$(ls -A "$dest")" ] || die "$dest is not an empty directory"; else mkdir -p "$dest"; fi
dest=$(cd "$dest" && pwd); S=$(mktemp -d); done_=; trap 'rm -rf "$S"; [ -n "$done_" ] || find "$dest" -mindepth 1 -delete' EXIT
# the proofs: the release's own gate, on the release's own trees and binary
tar -xzf "$tar" -C "$S" ./harness-trees ./bin/ao ./ci/gates/harness-proof-matches.sh 2>/dev/null || die "the release carries no harness-trees/ (it was not built with --prove), or is not a prebuilt release"
compgen -G "$S/harness-trees/*/*/" >/dev/null || die "the release carries no harness tree"
out=$(cd "$S" && bash ci/gates/harness-proof-matches.sh "$S/harness-trees" "$S/bin/ao" all 2>&1) || die "a tree of the release has no passing proof of exactly its bytes (was it built with --prove?): $out"
[ "$(jq 'length' "$S/harness-trees/PROOFS.json")" -gt 0 ] || die "the release's PROOFS.json holds no proof"
git archive --format=tar "$rev" | tar -x -C "$dest"
mkdir -p "$dest/harness"; install -m 0644 "$S/harness-trees/PROOFS.json" "$dest/harness/PROOFS.json"
gates=
if [ -f "$dest/ci/gates/private-values.sh" ]; then
  GIT_DIR=/nonexistent bash "$dest/ci/gates/private-values.sh" >&2 || { echo "public-copy: private-values found what is shown above; the directory is emptied again" >&2; exit 1; }; gates="private-values ok"
else gates="private-values NOT RUN (the commit has no ci/gates/private-values.sh)"; fi
GL=${GITLEAKS:-/usr/local/lib/paranoia/gitleaks}; pin=$(sed -n 's/^GITLEAKS_VERSION=//p' "$dest/ops/pins.txt" 2>/dev/null || true)
if [ ! -f "$dest/ci/gates/secrets.sh" ]; then gates="$gates, secrets NOT RUN (the commit has no ci/gates/secrets.sh)"
elif [ -n "$pin" ] && [ "$("$GL" version 2>/dev/null || true)" = "$pin" ] && command -v git >/dev/null; then
  git init -q --bare "$S/g.git"
  # the copy has no history: a base of the caller (the merge gates) is not one of its commits
  env -u MERGE_GATES_BASE GIT_DIR=$S/g.git GIT_WORK_TREE="$dest" bash "$dest/ci/gates/secrets.sh" >&2 || { echo "public-copy: secrets found what is shown above; the directory is emptied again" >&2; exit 1; }; gates="$gates, secrets ok"
else gates="$gates, secrets NOT RUN (gitleaks ${pin:-of ops/pins.txt} is not at $GL: set GITLEAKS, or run ci/gates/secrets.sh on the copy once it is a git repository)"; fi
done_=1
echo "public-copy: $dest holds commit $rev ($(find "$dest" -type f | wc -l) files) and harness/PROOFS.json; $gates. No commit was made and nothing was pushed." >&2
jq -r '.[] | "public-copy: proof \(.name) \(.version) tree \(.tree_sha256[0:12]) \(.result) (release \(.release), \(.ran_at))"' "$dest/harness/PROOFS.json" >&2
echo "RESULT public_copy=$dest commit=$rev proofs=$(jq 'length' "$dest/harness/PROOFS.json") gates=$(tr ' ' '_' <<<"$gates")"
