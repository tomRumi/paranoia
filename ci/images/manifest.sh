#!/usr/bin/env bash
# ci/images/manifest.sh <image>: every package an image holds with its version, one per line, sorted. apt always; npm (global, with dependencies) when the image has npm.
# ci/images/<name>.packages is the committed copy; ci/items/M0.5.sh compares. A rebuild that differs is a change somebody must look at and commit.
set -euo pipefail
exec podman run --rm --user 0 "$1" sh -c '
dpkg-query -W -f "apt:\${Package}=\${Version}\n"
if command -v npm >/dev/null 2>&1; then for d in $(npm ls -g --all --parseable 2>/dev/null | sed 1d); do [ -f "$d/package.json" ] && jq -r "\"npm:\" + .name + \"@\" + .version" "$d/package.json"; done; fi' | sort -u
