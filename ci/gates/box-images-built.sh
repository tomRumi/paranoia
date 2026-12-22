#!/usr/bin/env bash
# Gate: every image the product names is one the install has (journey 4.3, 2026-11-20: the git helper's image localhost/ao-tools-build:1 was named by cmd/ao/walls.go and built by
# nothing; review of PR #48: the build's own list drifted from the code's). The box images have ONE list, images/tools/images.txt (pkg/boximages builds from it). Rules:
#  1. each localhost/ao-tools-<kind>:<tag> named in cmd, pkg, web (not tests), seed or ops is an image of images.txt;
#  2. nothing else lists them: no script or Go file outside pkg/boximages loops over tags or builds one (`podman build` of an ao-tools image), so a new tag is a line of images.txt;
#  3. ops/deploy.sh runs `box-images build --record` (it builds what is missing or out of date and records the digests);
#  4. the git helper's pin IMG_TOOLS_GIT (ops/pins.txt) is the default of cmd/ao/walls.go and pkg/skills, and app.env carries it as AO_GIT_IMAGE;
#  5. the project-image builder's two images are tied the same way: app.env's AO_HOLDER_IMAGE and AO_BUILDER_IMAGE come from IMG_ALPINE and IMG_BUILDER, the two images the deploy pulls.
# Shown able to fail: the reviewer's experiment (the pin and the walls default moved to :3, nothing else) is applied to a copy, and the gate must refuse the copy.
set -euo pipefail; cd "$(dirname "$0")/../.."
REF='localhost/ao-tools-[a-z]+:[0-9]+'
check() { # <tree> : prints what is wrong, nothing when every rule holds
  local d=$1 list refs pin f
  list=$(grep -vE '^[[:space:]]*(#|$)' "$d/images/tools/images.txt" | awk '{print $1}' | sort -u)
  [ -n "$list" ] || { echo "images/tools/images.txt lists no image"; return; }
  refs=$( (cd "$d" && for f in $(grep -rlE --include='*.go' --include='*.json' --include='*.sh' --include='*.txt' "$REF" cmd pkg web seed ops | grep -v '_test\.go$'); do grep -oE "$REF" "$f"; done) | sort -u)
  [ -n "$refs" ] || echo "found no image reference in the code: the gate looks in the wrong place"
  comm -23 <(echo "$refs") <(echo "$list") | sed 's/^/named by the product but not in images\/tools\/images.txt (a fresh install never builds it, and every card that needs it blocks): /'
  (cd "$d" && grep -rnE --include='*.go' --include='*.sh' "for [a-z]+ in [^;]*(build|review|browser):[0-9]|podman build[^#]*ao-tools-|for tag in" cmd pkg web ops 2>/dev/null | grep -v '^pkg/boximages/' | grep -v '_test\.go:') \
    | sed 's/^/a second list of the box images (only images\/tools\/images.txt lists them; pkg\/boximages builds): /' || true
  grep -qE 'box-images build --record' < <(grep -vE '^[[:space:]]*#' "$d/ops/deploy.sh") || echo "ops/deploy.sh does not run box-images build --record: a fresh install never builds the box images"
  pin=$(sed -n 's/^IMG_TOOLS_GIT=//p' "$d/ops/pins.txt")
  [ -n "$pin" ] || echo "ops/pins.txt has no IMG_TOOLS_GIT: the git helper's image is not pinned where the other images are"
  for f in cmd/ao/walls.go pkg/skills/skills.go; do grep -q "envOr(\"AO_GIT_IMAGE\", \"$pin\")" "$d/$f" || echo "IMG_TOOLS_GIT ($pin) is not the git helper's default (AO_GIT_IMAGE) in $f"; done
  grep -q 'AO_GIT_IMAGE=${IMG_TOOLS_GIT' "$d/ops/instance.sh" || echo "ops/instance.sh does not give the app AO_GIT_IMAGE from IMG_TOOLS_GIT"
  grep -q 'AO_HOLDER_IMAGE=${IMG_ALPINE' "$d/ops/instance.sh" && grep -q 'AO_BUILDER_IMAGE=${IMG_BUILDER' "$d/ops/instance.sh" \
    || echo "ops/instance.sh does not give the app AO_HOLDER_IMAGE and AO_BUILDER_IMAGE from IMG_ALPINE and IMG_BUILDER"
  grep -qF 'for img in "$IMG_ALPINE" "$IMG_BUILDER"; do' "$d/ops/deploy.sh" || echo "ops/deploy.sh does not pull IMG_ALPINE and IMG_BUILDER, the images AO_HOLDER_IMAGE and AO_BUILDER_IMAGE name"
  if grep -rqE --include='*.go' 'envOr\("AO_(HOLDER|BUILDER)_IMAGE", *"' "$d/cmd" "$d/pkg"; then echo "AO_HOLDER_IMAGE or AO_BUILDER_IMAGE has a default in the code: it must come from the pins only"; fi
}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
mkdir -p "$T/x"; for p in cmd pkg web seed ops images; do cp -r "$p" "$T/x/"; done
sed -i 's#^IMG_TOOLS_GIT=localhost/ao-tools-build:1#IMG_TOOLS_GIT=localhost/ao-tools-build:3#' "$T/x/ops/pins.txt"
sed -i 's#envOr("AO_GIT_IMAGE", "localhost/ao-tools-build:1")#envOr("AO_GIT_IMAGE", "localhost/ao-tools-build:3")#' "$T/x/cmd/ao/walls.go" "$T/x/pkg/skills/skills.go"
grep -q 'not in images/tools/images.txt.*localhost/ao-tools-build:3' < <(check "$T/x") || { echo "box-images-built: the gate is broken: a tag bump of the pin and the defaults alone (no line in images.txt) passed it"; exit 1; }
out=$(check .)
[ -z "$out" ] || { echo "box-images-built:"; echo "$out" | sed 's/^/  /'; exit 1; }
echo "box-images-built ok"
