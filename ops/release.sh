#!/usr/bin/env bash
# ops/release.sh : root's copy of this repository's HEAD commit on the box (LLD 3.2). Root runs, sources and installs code only from a release, never from the CI user's tree, which runs
# code nobody has reviewed. Run on the Mac (the trusted source; the sudo password is never printed). Prints the release directory on stdout, the rest on stderr.
#   the release   `git archive` of HEAD, plus the memory service's source at its pin (HMS_COMMIT in that commit's ops/pins.txt) under hms-src/, and the sha256 of those bytes, both made here
#   on the box    ops/release-recv.sh, sent ahead of the tarball, refuses it unless its sha256 is this one, then unpacks and builds it (ops/build.sh) into /usr/local/lib/paranoia/<commit>/
# Uncommitted changes are not in a release: commit first. A commit already on the box with the same sha256 and kind is not sent again. HMS_REPO: the hms checkout (as ops/hms-sync.sh).
#   the kind      KIND=main when HEAD is a commit of main's first-parent line (main's tip or an older main commit, so a rollback can be released again; a commit that came in
#                 only through a merged side branch is not) and no tracked file differs from it, else KIND=branch (file KIND beside RELEASE). Production takes only main (ops/main-only.sh).
# The box's ssh names and the password's variable come from ops/box-env.sh.
set -euo pipefail; cd "$(dirname "$0")/.."; . ops/box-env.sh
[ -n "$SUDO_PASS" ] || { echo "release: $BOX_SUDO_VAR is not set" >&2; exit 1; }
rev=$(git rev-parse HEAD); D=/usr/local/lib/paranoia/$rev
kind=branch; git rev-list --first-parent refs/heads/main 2>/dev/null | grep -x "$rev" >/dev/null && [ -z "$(git status --porcelain --untracked-files=no)" ] && kind=main   # untracked files are never in a release
ver=$(ops/version.sh "$rev")   # VERSION's major.minor and the patch count (ops/version.sh): computed here, where the history is
hms=$(git show "$rev:ops/pins.txt" | sed -n 's/^HMS_COMMIT=//p'); repo=${HMS_REPO:-$(cd .. && pwd)/harness-memory-service}
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
{ git archive --format=tar "$rev"; [ -z "$hms" ] || git -C "$repo" archive --format=tar --prefix=hms-src/ "$hms"; } > "$t/r.tar"
sha=$(shasum -a 256 "$t/r.tar" | cut -d' ' -f1)
if [ "$(ssh "$BOX_ADMIN" "sed -n 's/^sha256=//p' $D/RELEASE 2>/dev/null; cat $D/KIND 2>/dev/null" | tr '\n' ' ' || true)" = "$sha KIND=$kind " ]; then echo "release: $rev is on the box (sha256 $sha, KIND=$kind)" >&2; echo "$D"; exit 0; fi
echo "release: $rev (version $ver)${hms:+ with hms $hms}, KIND=$kind, $(wc -c < "$t/r.tar" | tr -d ' ') bytes, sha256 $sha" >&2
out=$({ printf '%s\n' "$SUDO_PASS"; printf 'REV=%s SHA=%s KIND=%s VER=%s\n' "$rev" "$sha" "$kind" "$ver"; cat ops/release-recv.sh; cat "$t/r.tar"; } | ssh "$BOX_ADMIN" 'sudo -S -p "" bash -s' 2>&1) || { echo "$out" >&2; exit 1; }
echo "$out" >&2
# the CI user's tested build of the same commit: said, not required (ci/checks.sh builds with the same flags)
mine=$(echo "$out" | sed -n 's/.*bin\/ao sha256 //p'); ci=$(ssh "$BOX_CI" "[ \"\$(cat /srv/ao_ci/src/REVISION)\" = $rev ] && sha256sum /srv/ao_ci/src/bin/ao" 2>/dev/null | cut -d' ' -f1 || true)
if [ -z "$ci" ]; then echo "release: the CI tree holds no build of $rev to compare" >&2; elif [ "$ci" = "$mine" ]; then echo "release: bin/ao is byte-identical to the CI user's build of $rev" >&2
else echo "release: bin/ao differs from the CI tree's bin/ao ($ci): a release's build holds its version and day (ops/build.sh), and ci/run.sh may have built an earlier sync" >&2; fi
echo "$D"
