#!/usr/bin/env bash
# Each package may import, besides stdlib, only what ci/imports.txt lists for it (design 20.2).
# Format: one "<package dir> <allowed prefix>" per line (ci/imports.txt says why); a prefix matches the import path or anything below it. "*" allows all (cmd/ao only).
set -euo pipefail
cd "$(dirname "$0")/.."; export PATH=/usr/local/lib/paranoia/go/bin:$PATH GOPATH=${GOPATH:-/srv/ao_ci/gopath} GOFLAGS=-mod=vendor GOPROXY=off
rc=0
list=${IMPORTS_LIST:-ci/imports.txt}   # another list is for ci/gates/lists-merge.sh, which shows this check red
long=$(awk '$1 !~ /^#/ && NF > 2 {print $1}' "$list")
[ -z "$long" ] || { echo "imports: more than one import on a line in ci/imports.txt (one per line): $(tr '\n' ' ' <<<"$long")"; rc=1; }
while IFS='|' read -r dir imps; do
  rel=${dir#agent_orchestrator/}; [ "$dir" = agent_orchestrator ] && rel=.
  lines=$(awk -v p="$rel" '$1 == p {print $1, $2}' "$list")
  if [ -z "$lines" ]; then echo "imports: package $rel has no line in ci/imports.txt"; rc=1; continue; fi
  allow=$(cut -d' ' -f2 <<<"$lines" | tr '\n' ' ')
  case "$rel $imps" in "cmd/ao "*/fakes*|"cmd/ao "*/fakes|"cmd/ao "*/memfake*) echo "imports: cmd/ao imports a fakes package: a test double must not be selectable in the product binary (engine review F2)"; rc=1;; esac
  case " $allow " in *" * "*) continue;; esac
  for i in $imps; do
    case "$i" in agent_orchestrator/*|*.*/*) ;; *) continue;; esac     # stdlib has no dot in the first element
    ok=0; for a in $allow; do case "$a" in agent_orchestrator/*) p=$a;; *) p=$a;; esac; case "$i" in "$p"|"$p"/*) ok=1;; esac; done
    [ $ok = 1 ] || { echo "imports: $rel imports $i, not allowed by ci/imports.txt"; rc=1; }
  done
done < <(go list -f '{{.ImportPath}}|{{join .Imports " "}}' ./... 2>/dev/null)
[ $rc = 0 ] && echo "imports ok"; exit $rc
