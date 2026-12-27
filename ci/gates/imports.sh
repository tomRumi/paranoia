#!/usr/bin/env bash
# ci/imports.sh as a gate: reviews and builders run ci/gates/*.sh, so a check that sits only in ci/checks.sh goes red unseen.
# A line that is there twice is refused first: ci/imports.txt merges by union, and two copies of one import (or of a bare package) would outlive the removal of one of them.
set -euo pipefail; cd "$(dirname "$0")/../.."
dups() { grep -vE '^[[:space:]]*(#|$)' "$1" | awk '{$1 = $1; print}' | sort | uniq -d; }
T=$(mktemp); trap 'rm -f "$T"' EXIT
printf 'pkg/a\npkg/a x\npkg/b x\npkg/a y\npkg/a  x\n' >"$T"; [ "$(dups "$T")" = 'pkg/a x' ] || { echo "imports: the duplicate check is broken (it must find 'pkg/a x' and nothing else)"; exit 1; }
d=$(dups ci/imports.txt); [ -z "$d" ] || { echo "imports: listed more than once in ci/imports.txt (keep one of each): $d" | tr '\n' ' '; echo; exit 1; }
exec ci/imports.sh
