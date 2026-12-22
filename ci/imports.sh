#!/usr/bin/env bash
# Each package may import, besides stdlib, only what ci/imports.txt lists for it (design 20.2).
# Format: "<package dir> <allowed prefix> ..." ; a prefix matches the import path or anything below it. "*" allows all (cmd/ao only).
set -euo pipefail
cd "$(dirname "$0")/.."; export PATH=/usr/local/lib/paranoia/go/bin:$PATH GOPATH=${GOPATH:-/srv/ao_ci/gopath} GOFLAGS=-mod=vendor GOPROXY=off
rc=0
while IFS='|' read -r dir imps; do
  rel=${dir#agent_orchestrator/}; [ "$dir" = agent_orchestrator ] && rel=.
  line=$(grep -E "^$rel( |$)" ci/imports.txt || true)
  if [ -z "$line" ]; then echo "imports: package $rel has no line in ci/imports.txt"; rc=1; continue; fi
  allow=${line#"$rel"}
  case "$rel $imps" in "cmd/ao "*/fakes*|"cmd/ao "*/fakes|"cmd/ao "*/memfake*) echo "imports: cmd/ao imports a fakes package: a test double must not be selectable in the product binary (engine review F2)"; rc=1;; esac
  case " $allow " in *" * "*) continue;; esac
  for i in $imps; do
    case "$i" in agent_orchestrator/*|*.*/*) ;; *) continue;; esac     # stdlib has no dot in the first element
    ok=0; for a in $allow; do case "$a" in agent_orchestrator/*) p=$a;; *) p=$a;; esac; case "$i" in "$p"|"$p"/*) ok=1;; esac; done
    [ $ok = 1 ] || { echo "imports: $rel imports $i, not allowed by ci/imports.txt"; rc=1; }
  done
done < <(go list -f '{{.ImportPath}}|{{join .Imports " "}}' ./... 2>/dev/null)
[ $rc = 0 ] && echo "imports ok"; exit $rc
