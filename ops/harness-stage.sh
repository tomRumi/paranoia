#!/usr/bin/env bash
# ops/harness-stage.sh DEST [--release] : stage the two real harness trees under DEST/<name>/<version>/ : the pinned download (hash checked), our glue (harness/<name>/run and harness/lib/common.sh as lib.sh),
# the static forwarder bin/sockfwd, and manifest.json. A tree is mounted read-only at /opt/harness, hashed by `ao harness install` (design 8.1). Safe to run again: a tree that is complete is kept.
# Used by ci/harness-proof/stage.sh (DEST=/srv/ao_ci/data/harness) and by ops/release-build.sh (--release, v3 M3 §4.6). Needs curl, tar, openssl, sha256sum, jq; bin/sockfwd must exist in the source tree.
# HARNESS_DL: where the downloads are kept (default DEST/dl); a file there is used again only when its hash is the pin's.
# --release: the trees a release ships (ops/release-build.sh): also the fake harness (harness/fake/run and a manifest, at seed/base.json's name and version), no download directory left in
# DEST, and the modes NORMALISED: the tree hash covers each file's mode (pkg/seed TreeSHA256), and tar applies the umask of whoever unpacks, so the same pins give the same hashes only
# when every file is u=rwX,go=rX (0755 or 0644) whatever the build user's umask. The release's tar then writes owner 0, and a target keeps those modes (rsync -a).
set -euo pipefail
cd "$(dirname "$0")/.."; . ops/pins.txt
DEST=${1:?usage: ops/harness-stage.sh DEST [--release]}; REL=; [ "${2:-}" != --release ] || REL=1
DL=${HARNESS_DL:-$DEST/dl}; mkdir -p "$DEST" "$DL"
[ -x bin/sockfwd ] || { echo "harness-stage: bin/sockfwd is not built (go build -o bin/ ./cmd/sockfwd)"; exit 1; }
glue() { # tree name auth-json
  install -m 0755 "harness/$2/run" "$1/run"; install -m 0644 harness/lib/common.sh "$1/lib.sh"; install -m 0755 bin/sockfwd "$1/sockfwd"
  # needs: the commands the glue runs in the image (run, lib.sh); an image checked without one is refused before a run (pkg/ready image_lacks_harness_needs, pkg/imagebuild probe.go)
  printf '{"name":"%s","version":"%s","auth":%s,"needs":["bash","jq","sed","timeout","mktemp","md5sum"]}\n' "$2" "$(basename "$1")" "$3" > "$1/manifest.json"
}
sha256_is() { [ -f "$1" ] && [ "$(sha256sum "$1" | cut -d' ' -f1)" = "$2" ]; }
sha512_is() { [ -f "$1" ] && [ "$(openssl dgst -sha512 -binary "$1" | base64 -w0)" = "$2" ]; }
P=$DEST/pi/$PI_VERSION
if [ ! -x "$P/pi/pi" ]; then
  sha256_is "$DL/pi.tgz" "$PI_SHA256" || curl -4 -fsSL "$PI_URL" -o "$DL/pi.tgz"
  sha256_is "$DL/pi.tgz" "$PI_SHA256" || { echo "pi tarball sha256 mismatch"; exit 1; }
  rm -rf "$P"; mkdir -p "$P"; tar -xzf "$DL/pi.tgz" -C "$P"
fi
[ -x "$P/pi/pi" ] || { echo "pi binary not at $P/pi/pi; layout:"; ls "$P" "$P/pi" | head; exit 1; }
glue "$P" pi '["bearer","none"]'
C=$DEST/claude/$CC_VERSION
if [ ! -x "$C/claude" ]; then
  sha512_is "$DL/cc.tgz" "$CC_SHA512_B64" || curl -4 -fsSL "$CC_URL" -o "$DL/cc.tgz"
  sha512_is "$DL/cc.tgz" "$CC_SHA512_B64" || { echo "claude tarball sha512 mismatch"; exit 1; }
  rm -rf "$C"; mkdir -p "$C"; tar -xzf "$DL/cc.tgz" -C "$C" --strip-components=1 package/claude package/LICENSE.md package/package.json
  chmod 0755 "$C/claude"
fi
glue "$C" claude '["anthropic_oauth","anthropic_key"]'
install -m 0644 harness/claude/stream.sh "$C/stream.sh"
if [ -n "$REL" ]; then
  # the fake harness: POSIX sh, no download. It takes the sign-in kind of the placeholder provider and of the fake-provider test module (none): the one kind it is made for, so a form on
  # fake moves to claude or pi when a provider with a real sign-in is picked (web/screens/setup harnessOpts). `ao harness install` needs the kinds named.
  fn=$(jq -r .harness.name seed/base.json); fv=$(jq -r .harness.version seed/base.json); F=$DEST/$fn/$fv
  rm -rf "$F"; mkdir -p "$F"; install -m 0755 harness/fake/run "$F/run"
  printf '{"name":"%s","version":"%s","auth":["none"]}\n' "$fn" "$fv" > "$F/manifest.json"
  [ -n "${HARNESS_DL:-}" ] || rm -rf "$DL"
  chmod -R u=rwX,go=rX "$DEST"; chmod 0755 "$P/run" "$P/sockfwd" "$P/pi/pi" "$C/run" "$C/sockfwd" "$C/claude" "$F/run"
fi
for d in "$P" "$C" ${REL:+"$F"}; do echo "$(basename "$(dirname "$d")") $(basename "$d"): $(du -sh "$d" | cut -f1)"; done
