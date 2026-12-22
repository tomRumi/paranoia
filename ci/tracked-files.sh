#!/usr/bin/env bash
# No tracked file over 1 MiB, none that is an executable binary (ELF or Mach-O magic), unless listed in ci/tracked-files-allow.txt (one path per line, '#' comments).
# Why: a built `ao` binary (26 MB) was committed once; this stops the next one at the checks, not in review.
set -euo pipefail
cd "$(dirname "$0")/.."
git rev-parse --is-inside-work-tree >/dev/null 2>&1 || { echo "tracked-files: this tree has no .git, so there is no list of tracked files; run it in a clone (a chain tree is made by git clone)"; exit 1; }
allow=ci/tracked-files-allow.txt; bad=0
while IFS= read -r -d '' f; do
  [ -f "$f" ] || continue
  grep -qxF -- "$f" <(grep -v '^[[:space:]]*#' "$allow" 2>/dev/null || true) && continue
  size=$(wc -c <"$f"); why=""
  [ "$size" -gt 1048576 ] && why="over 1 MiB ($size bytes)"
  magic=$(head -c4 "$f" | od -An -tx1 | tr -d ' \n')
  case "$magic" in 7f454c46|feedface|feedfacf|cefaedfe|cffaedfe|cafebabe) why="${why:+$why, }executable binary (magic $magic)";; esac
  [ -z "$why" ] || { echo "tracked-files: $f: $why"; bad=1; }
done < <(git ls-files -z)
[ "$bad" = 0 ] || { echo "tracked-files: remove it, or list a real exception in $allow"; exit 1; }
echo "tracked-files ok"
