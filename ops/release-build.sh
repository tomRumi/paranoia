#!/usr/bin/env bash
# ops/release-build.sh [--source] <out dir> [commit] : a release of a commit, made on the build box (no Mac, no ssh, no password, no root).
# The release is `git archive` of the commit, plus the memory service's source at its pin (HMS_COMMIT in that commit's ops/pins.txt) under hms-src/. By default it is the PRODUCT
# artifact (v3 M2): that tree with its binaries prebuilt here, by the commit's own ops/build.sh with the Go of its ops/pins.txt (BUILD_HOME: the build user's directory for the Go
# and the caches, default ~/.cache/paranoia-build), into bin/: ao, ao-broker, aclhelper, sockfwd, hms. bin/SHA256SUMS lists every file of bin/; REVISION, RELEASE_VERSION and
# RELEASED are written before the build (the binaries carry them). The target then needs no Go and downloads no module: ops/release-recv.sh checks bin/SHA256SUMS and builds nothing.
# --source: the source-only release (the bytes ops/release.sh sends; the target builds it, fetching Go and hms's modules).
# The prebuilt release also carries the HARNESS TREES (v3 M3 §4.6) in harness-trees/<name>/<version>/: fake, pi and claude at the commit's pins, staged here once by the commit's own
# ops/harness-stage.sh --release (modes normalised, so the tree hash is the same on every target), with harness-trees/PROOFS.json and harness-trees/SHA256SUMS (every file of
# harness-trees/, checked by ops/release-recv.sh as bin/ is). ops/deploy.sh installs them with `ao harness install --proof`: a tree is proven on the target only by a proof of exactly its
# bytes. Downloads are kept in BUILD_HOME/harness-dl (used again only when the pin's hash matches).
# --prove[=name,...]: the trees are proven before the tarball is made: a copy of them and of the release's ci/, ops/, harness/, pkg/, bin/ goes to a hand-off directory under /var/tmp,
# WORLD-READABLE (0755, so the CI user can read it): it holds only what the release itself publishes (public bits, no secret, no key), and it is removed when the build ends, and HARNESS_PROVER (default `sudo -n -u ao_ci -H`: the CI user owns the test stack) runs the release's own ci/harness-proof/prove-release.sh on it; its PROOFS.json
# goes into harness-trees/. Then ci/gates/harness-proof-matches.sh recomputes every tree's hash with the release's bin/ao and fails the build unless each named harness (default: all) has a
# passing proof of exactly its bytes. fake needs only rootless podman; pi and claude need the CI stack up (the box's CI step at release time, prove-release.sh says how). With none of
# --prove, --unproven and --source: a commit that holds harness/PROOFS.json (a published copy of the source: ops/public-copy.sh puts there the proofs our CI made) builds with those proofs, and
# the gate requires one of exactly the bytes of EVERY tree, so any other byte fails the build in words (the pinned downloads and the normalised modes make the trees the same on every build
# machine); a commit without it is refused (exit 2, naming the three ways). --unproven: PROOFS.json is [] and the trees ship unproven (the harness box says "not proven", no agent can run;
# nothing is marked proven without a proof).
# Into <out dir> it writes four files, and changes nothing else:
#   paranoia-<commit>.tar   the release (gzip-compressed when prebuilt; ops/release-recv.sh reads either)
#   paranoia-<commit>.meta  one shell line, REV= SHA= KIND= VER=, as ops/release.sh puts in front of ops/release-recv.sh
#   release-recv.sh         the commit's own ops/release-recv.sh (the root half that checks and unpacks it, and builds a source release)
#   paranoia-<commit>.SHA256SUMS   sha256 of the tarball and of release-recv.sh, for the operator to compare with what they downloaded
# On the target, as root, the receive is the one ops/release.sh does over ssh (a pipe: bash reads it a byte at a time, so the tarball after the script reaches its `cat`):
#   cd <dir with the files> && sha256sum -c paranoia-<commit>.SHA256SUMS && { cat paranoia-<commit>.meta release-recv.sh paranoia-<commit>.tar; } | sudo bash -s
# which leaves /usr/local/lib/paranoia/<commit>/. Then ops/install.sh from that tree.
#   commit   default: the tip of MAIN_REF. KIND=main when the commit is on MAIN_REF's first-parent line (default refs/remotes/forgejo/main, Forgejo's protected main, fetched first, else
#            refs/remotes/origin/main, as a plain clone has; neither: refused, naming MAIN_REF),
#            else KIND=branch. `git archive` of a commit never holds uncommitted changes, so the working tree does not count here (it does in ops/release.sh, which archives HEAD).
# UPDATE_FROM (in the tree) names the GitHub repository the source came from: AO_UPDATE_FROM, else the clone's origin, when that is https://github.com/<owner>/<repo>; else no file.
# HMS_REPO: the hms checkout (as ops/release.sh; default ../harness-memory-service); its pin must be in it (git fetch there first); with none (no HMS_REPO and no checkout at the default place), no memory service is built or shipped. RESULT lines on stdout, the rest on stderr.
# GIT_DIR: the repository the commit is read from, when it is not this script's own checkout (git's own variable; HMS_REPO is read without it). ops/autodeploy.sh, on the box that
# builds Paranoia, runs this script as root on root's bare mirrors (GIT_DIR, MAIN_REF=refs/heads/main, HMS_REPO, BUILD_HOME=/usr/local/lib/paranoia) with --prove: the box's own
# release is the product's, its harness trees proven by its CI user.
set -euo pipefail; WD=$PWD; cd "$(dirname "$0")/.."   # WD: a relative <out dir> is the caller's, and the steps below change directory
SOURCE=; PROVE=; UNPROVEN=
while :; do case ${1:-} in --source) SOURCE=1; shift;; --unproven) UNPROVEN=1; shift;; --prove) PROVE=all; shift;; --prove=*) PROVE=${1#--prove=}; PROVE=${PROVE//,/ }; shift;; *) break;; esac; done
[ -z "$SOURCE" ] || [ -z "$PROVE" ] || { echo "release-build: --prove proves the trees a prebuilt release carries; a --source release carries none" >&2; exit 2; }
[ -z "$UNPROVEN" ] || [ -z "$PROVE" ] || { echo "release-build: --unproven and --prove contradict each other: give one of them, not both" >&2; exit 2; }
[ -z "$UNPROVEN" ] || [ -z "$SOURCE" ] || { echo "release-build: --unproven is for a prebuilt release; a --source release carries no harness trees" >&2; exit 2; }
out=${1:?usage: ops/release-build.sh [--source | --prove[=name,...] | --unproven] <out dir> [commit]}; case $out in /*) ;; *) out=$WD/$out;; esac
if [ -z "${MAIN_REF:-}" ]; then   # Forgejo's main where Paranoia is built, else the main of a plain clone; neither: refused in words
  for r in refs/remotes/forgejo/main refs/remotes/origin/main; do git rev-parse -q --verify "$r^{commit}" >/dev/null && { MAIN_REF=$r; break; }; done
  [ -n "${MAIN_REF:-}" ] || { echo "release-build: this repository has no refs/remotes/forgejo/main and no refs/remotes/origin/main, so there is no main to measure the commit against. Set MAIN_REF to the ref that is main (in a clone made by hand: MAIN_REF=refs/heads/main), and run it again." >&2; exit 1; }
fi
rev=$(git rev-parse "${2:-$MAIN_REF}^{commit}")
# with none of the three flags the commit's own shipped proofs (harness/PROOFS.json, put there by ops/public-copy.sh) are used; without them the build is refused
SHIPPED=; if [ -z "$SOURCE$PROVE$UNPROVEN" ]; then
  git cat-file -e "$rev:harness/PROOFS.json" 2>/dev/null && SHIPPED=1 || { echo "release-build: this release would carry no proof of any harness, so no agent could run on it, and commit $rev ships no harness/PROOFS.json. Add --prove (proves every harness as the CI user with our CI stack; --prove=fake proves only the fake one), or --unproven to build one on purpose without proof (no agent can run on it), or --source for the source-only release the target builds itself. A published copy of the source carries its proofs in harness/PROOFS.json, and then none of the three is needed." >&2; exit 2; }
fi
kind=branch; git rev-list --first-parent "$MAIN_REF" | grep -x "$rev" >/dev/null && kind=main   # not grep -q: under pipefail its early exit fails the writer
ver=$(ops/version.sh "$rev")
hms=$(git show "$rev:ops/pins.txt" | sed -n 's/^HMS_COMMIT=//p'); repo=${HMS_REPO:-$(cd .. && pwd)/harness-memory-service}
# the memory service is a product of its own (owner, 2026-12-17): with no checkout given and none at the default place, the release is built without it (memory cannot be
# attached from it, and the install says so); a checkout that is given or there must hold the pin
if [ -n "$hms" ] && [ -z "${HMS_REPO:-}" ] && [ ! -d "$repo" ]; then echo "release-build: no harness-memory checkout ($repo; HMS_REPO): this release carries no memory service" >&2; hms=; fi
[ -z "$hms" ] || env -u GIT_DIR git -C "$repo" cat-file -e "$hms^{commit}" 2>/dev/null || { echo "release-build: the memory service's pin $hms is not in $repo (git fetch there first)" >&2; exit 1; }
mkdir -p "$out"; t=$(mktemp -d "$out/.rb.XXXXXX"); h=; trap 'chmod -R u+w "$t" 2>/dev/null; rm -rf "$t" ${h:+"$h"}' EXIT; trap 'exit 143' TERM   # a stop (ops/autodeploy.sh's timeout) removes the build and the hand-off too
# UPDATE_FROM: the GitHub repository this release's source came from, which is where an install without a Forgejo read credential updates from (ops/autodeploy-github.sh).
# AO_UPDATE_FROM, else the clone's origin (with GIT_DIR, that repository's). Only a plain https://github.com address counts: nothing with a login or token in it is ever written.
from=${AO_UPDATE_FROM:-}; [ -n "$from" ] || from=$(git remote get-url origin 2>/dev/null || true); from=${from%/}; from=${from%.git}
[[ $from =~ ^https://github\.com/[A-Za-z0-9-]+/[A-Za-z0-9._-]+$ ]] || from=
[ -z "$from" ] || printf '%s\n' "$from" > "$t/UPDATE_FROM"
{ git archive --format=tar "$rev"; [ -z "$hms" ] || env -u GIT_DIR git -C "$repo" archive --format=tar --prefix=hms-src/ "$hms"; [ -z "$from" ] || tar -C "$t" --owner=0 --group=0 -cf - UPDATE_FROM; } > "$t/r.tar"
if [ -z "$SOURCE" ]; then
  mkdir "$t/tree"; tar -x -i -f "$t/r.tar" -C "$t/tree"; rm -f "$t/r.tar"
  # what ops/release-recv.sh writes for a source release, written here instead: the binaries carry the revision, version and day
  printf '%s\n' "$rev" > "$t/tree/REVISION"; printf '%s\n' "$ver" > "$t/tree/RELEASE_VERSION"; TZ=Europe/Paris date +%F > "$t/tree/RELEASED"
  BH=${BUILD_HOME:-$HOME/.cache/paranoia-build}; mkdir -p "$BH"
  # root's Go at the same pin, when the build box has it, is used read-only instead of a second copy (a link; ops/build.sh fetches its own when the version differs)
  . "$t/tree/ops/pins.txt"
  [ -e "$BH/go" ] || ! grep -q "go$GO_VERSION " < <(/usr/local/lib/paranoia/go/bin/go version 2>/dev/null) || ln -s /usr/local/lib/paranoia/go "$BH/go"
  BUILD_HOME=$BH bash "$t/tree/ops/build.sh" "$t/tree" >&2
  (cd "$t/tree/bin" && find . -maxdepth 1 -type f ! -name SHA256SUMS -printf '%f\n' | LC_ALL=C sort | xargs sha256sum > SHA256SUMS)
  echo "release-build: bin/ $(du -sh "$t/tree/bin" | cut -f1): $(cut -c67- "$t/tree/bin/SHA256SUMS" | tr '\n' ' ')" >&2
  # the harness trees and their proof (v3 M3 §4.6); a commit from before them (its harness-stage.sh has no --release) ships none, as it always did
  HT=$t/tree/harness-trees; trees=none proven=none
  if grep -q -- '--release' "$t/tree/ops/harness-stage.sh" && [ -f "$t/tree/ci/gates/harness-proof-matches.sh" ]; then
    (umask 022; HARNESS_DL=$BH/harness-dl bash "$t/tree/ops/harness-stage.sh" "$HT" --release) | sed 's/^/release-build: harness /' >&2
    if [ -n "$PROVE" ]; then
      h=$(mktemp -d /var/tmp/paranoia-prove.XXXXXX); chmod 0755 "$h"; mkdir "$h/src"
      cp -a "$HT" "$h/trees"; cp -a "$t/tree"/{ci,ops,harness,pkg,bin,REVISION,RELEASE_VERSION} "$h/src/"; chmod -R a+rX "$h"
      names=; [ "$PROVE" = all ] || names=$PROVE
      echo "release-build: proving ${names:-every tree} as the CI user (${HARNESS_PROVER:-sudo -n -u ao_ci -H})" >&2
      # shellcheck disable=SC2086 # the prover is a command line, the names are words
      (cd "$h" && ${HARNESS_PROVER:-sudo -n -u ao_ci -H} bash "$h/src/ci/harness-proof/prove-release.sh" "$h/trees" $names) > "$t/proofs" \
        || { echo "release-build: the harness proof failed (above); no release was made" >&2; exit 1; }
      mv "$t/proofs" "$HT/PROOFS.json"; chmod 0644 "$HT/PROOFS.json"; rm -rf "$h"; h=
    elif [ -n "$SHIPPED" ]; then cp "$t/tree/harness/PROOFS.json" "$HT/PROOFS.json"; chmod 0644 "$HT/PROOFS.json"; PROVE=all   # the shipped proofs must cover every tree, byte for byte (the gate below)
    else echo '[]' > "$HT/PROOFS.json"; chmod 0644 "$HT/PROOFS.json"; fi
    # shellcheck disable=SC2086
    bash "$t/tree/ci/gates/harness-proof-matches.sh" "$HT" "$t/tree/bin/ao" ${PROVE:-none} >&2 || { echo "release-build: the harness trees and their proofs do not match (above); no release was made${SHIPPED:+ (the proofs shipped in harness/PROOFS.json are of other bytes than the trees this build made: build with --prove, or use the pinned downloads on a Linux amd64 machine)}" >&2; exit 1; }
    (cd "$HT" && find . -type f ! -name SHA256SUMS -printf '%P\n' | LC_ALL=C sort | xargs -d '\n' sha256sum > SHA256SUMS)
    trees=$(cd "$HT" && find . -mindepth 2 -maxdepth 2 -type d -printf '%P\n' | LC_ALL=C sort | tr '\n' ' '); proven=$(jq -r '[.[].name] | if length == 0 then "none" else join(",") end' "$HT/PROOFS.json")
    echo "release-build: harness-trees/ $(du -sh "$HT" | cut -f1): ${trees}proven: $proven" >&2
  fi
  # root's, mode 0755/0644 whatever the build user's umask: ops/release-recv.sh unpacks without owners and refuses group- or world-writable files
  chmod -R a+rX,go-w "$t/tree"   # readable and runnable by every user whatever the build umask (a 077 umask gave 0700 binaries the app user cannot run)
  tar -C "$t/tree" --owner=0 --group=0 --numeric-owner --sort=name -czf "$t/r.tar" .
fi
sha=$(sha256sum "$t/r.tar" | cut -d' ' -f1)
printf 'REV=%s SHA=%s KIND=%s VER=%s\n' "$rev" "$sha" "$kind" "$ver" > "$t/meta"
git show "$rev:ops/release-recv.sh" > "$t/recv"
printf '%s  paranoia-%s.tar\n%s  release-recv.sh\n' "$sha" "$rev" "$(sha256sum "$t/recv" | cut -d' ' -f1)" > "$t/sums"
mv -f "$t/r.tar" "$out/paranoia-$rev.tar"; mv -f "$t/meta" "$out/paranoia-$rev.meta"; mv -f "$t/recv" "$out/release-recv.sh"; mv -f "$t/sums" "$out/paranoia-$rev.SHA256SUMS"
echo "release-build: $rev (version $ver)${hms:+ with hms $hms}, KIND=$kind, $([ -n "$SOURCE" ] && echo source || echo prebuilt), $(wc -c < "$out/paranoia-$rev.tar") bytes, sha256 $sha" >&2
echo "RESULT release_commit=$rev"
echo "RESULT memory_service=$([ -n "$hms" ] && echo included || echo missing)"   # missing: an install with the memory service connected refuses this release
echo "RESULT release_kind=$kind version=$ver form=$([ -n "$SOURCE" ] && echo source || echo prebuilt)"
[ -n "$SOURCE" ] || echo "RESULT harness_trees=${trees% } proven=$proven"
echo "RESULT release_tar=$(cd "$out" && pwd)/paranoia-$rev.tar sha256=$sha"
