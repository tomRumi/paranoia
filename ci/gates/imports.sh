#!/usr/bin/env bash
# ci/imports.sh as a gate: reviews and builders run ci/gates/*.sh, so a check that sits only in ci/checks.sh goes red unseen.
# A package listed twice is refused first: ci/imports.sh joins every line it finds, so a second line (a merge that kept both sides) widens the fence unseen.
set -euo pipefail; cd "$(dirname "$0")/../.."
dups() { grep -vE '^[[:space:]]*(#|$)' "$1" | awk '{print $1}' | sort | uniq -d; }
T=$(mktemp); trap 'rm -f "$T"' EXIT
printf 'pkg/a x\npkg/b y\npkg/a z\n' >"$T"; [ "$(dups "$T")" = pkg/a ] || { echo "imports: the duplicate check is broken (missed pkg/a)"; exit 1; }
d=$(dups ci/imports.txt); [ -z "$d" ] || { echo "imports: listed more than once in ci/imports.txt (keep one line each): $d" | tr '\n' ' '; echo; exit 1; }
exec ci/imports.sh
