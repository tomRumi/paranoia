#!/usr/bin/env bash
# Gate: no new Python. A Python file outside vendor/ must be one of the files named in KNOWN below, the ones main held on 2026-12-15 (owner, slice 10: new code is Go and browser JS).
# Those files import only the standard library or a module of this repo, and no package manifest (package.json, package-lock.json, yarn.lock, requirements*.txt,
# pyproject.toml, Pipfile, Pipfile.lock, setup.py, setup.cfg) exists outside vendor/. Owner rule, slice 10: no pip and no npm on the box; a dependency comes as a pinned container image or not at all.
# A Python file is a tracked *.py, or a tracked file whose first line is a python shebang (the connectors). The standard library is the checked-in list ci/gates/py-stdlib.txt, which is
# `python3 -I -c 'import sys; print(*sorted(sys.stdlib_module_names), sep="\n")'` of the box's Python (3.14); a module of this repo is a tracked python file's name or a directory that holds one.
# ci/gates/py-stdlib-only.allow names the imports the owner has let stand ("file module"); an entry that matches nothing fails the gate.
# Only statements at the start of a line are read (an import inside a string that starts a line is a false hit: reword it). Python inside a shell heredoc is not read.
# Shown able to fail: the scan is applied to planted samples first, read by name (the live-bypass lesson, #124): it must refuse each bad one and pass each good one.
set -euo pipefail; cd "$(dirname "$0")/../.."
# KNOWN: the Python files main held on 2026-12-15. This list may only shrink, as files are ported to Go: never add a line. A line whose file is gone fails the gate (remove it).
KNOWN='ci/broker/mutants.py
ci/engine/judge.py
ci/engine/judge_test.py
ci/engine/mutate.py
ci/fake/fake_provider.py
ci/fake/fakeforgejo.py
ci/fake/testmcp.py
ci/fake/vault.py
ci/features/features.py
ci/harness-proof/mcp_tools.py
ci/harness-proof/mkseccomp.py
ci/offbox/summary.py
ci/recall/mcpclient.py
ci/recall/score.py
ci/wall/backend.py
connectors/claude/connector
connectors/forgejo/connector
connectors/github/connector
connectors/openrouter/connector
seed/connectors/fake/connector
seed/connectors/fake-provider/connector'
# SHIPPED: full paths the owner has let stand that are not Paranoia's own code: shipped text that projects copy into their CI and Paranoia never runs (owner, 2026-12-26, PAR-228).
# The import check applies to them as to every file.
SHIPPED='seed/shared/skills/ci-pipeline/templates/select.py'
STD=$PWD/ci/gates/py-stdlib.txt; ALLOW=$PWD/ci/gates/py-stdlib-only.allow
# imports FILE... : "file:line:module" for each top-level module a file imports, on any line: each statement of a ";" chain, indented or not, and __import__("m") or
# importlib.import_module("m"). A dynamic import whose name is not a string literal is "<dynamic>", which no list holds. Relative imports (this package's own) are left out.
imports() {
  awk '
    function emit(m) { sub(/^[ \t]+/, "", m); sub(/[ \t]+as[ \t]+.*$/, "", m); sub(/[ \t]+$/, "", m); sub(/\..*$/, "", m); if (m != "") print FILENAME ":" FNR ":" m }
    function stmt(l,   s, n, p, i) {
      if (l ~ /^[ \t]*import[ \t]+[A-Za-z_]/) { s = l; sub(/^[ \t]*import[ \t]+/, "", s); n = split(s, p, ","); for (i = 1; i <= n; i++) emit(p[i]) }
      else if (l ~ /^[ \t]*from[ \t]+[A-Za-z_][A-Za-z0-9_.]*[ \t]+import[ \t]/) { s = l; sub(/^[ \t]*from[ \t]+/, "", s); sub(/[ \t].*$/, "", s); emit(s) }
    }
    function dynamic(l,   r, m) {
      while (match(l, /(__import__|import_module)[ \t]*\(/)) {
        r = substr(l, RSTART + RLENGTH); l = r
        if (match(r, /^[ \t]*["\047]\./)) continue
        if (match(r, /^[ \t]*["\047][A-Za-z_][A-Za-z0-9_.]*["\047]/)) { m = substr(r, RSTART, RLENGTH); gsub(/[ \t"\047]/, "", m); emit(m) } else emit("<dynamic>")
      }
    }
    { l = $0; sub(/[ \t]*#.*$/, "", l); n = split(l, seg, ";"); for (i = 1; i <= n; i++) stmt(seg[i]); dynamic(l) }
  ' "$@"
}
# foreign STDLIB LOCAL FILE... : the imports of the files that are neither of the standard library nor of this repo beside the file (LOCAL: "dir module" lines, from localmods)
foreign() {
  local std=$1 loc=$2; shift 2
  imports "$@" | awk -F: -v S="$std" -v L="$loc" 'BEGIN { while ((getline m < S) > 0) ok[m] = 1; while ((getline m < L) > 0) here[m] = 1 }
    { d = $1; if (!sub(/\/[^\/]*$/, "", d)) d = "."; if (!($3 in ok) && !((d " " $3) in here)) print }'
}
# split_allowed ALLOW : reads hits "file:line:module" on stdin; prints the ones the allow file does not name as "HIT ...", and each allow entry no hit used as "STALE file module"
split_allowed() {
  awk -F: -v A="$1" 'BEGIN { while ((getline l < A) > 0) if (l !~ /^#/ && l ~ /[^ ]/) { split(l, w, " "); want[w[1] " " w[2]] = 1 } }
    { k = $1 " " $3; if (k in want) used[k] = 1; else print "HIT " $0 }
    END { for (k in want) if (!(k in used)) print "STALE " k }'
}
# unknown KNOWN : reads the tree's Python files on stdin; prints each one KNOWN does not name as "NEW file", and each KNOWN line that is not in the tree as "GONE file"
unknown() { awk -v K="$1" 'BEGIN { n = split(K, k, "\n"); for (i = 1; i <= n; i++) if (k[i] != "") known[k[i]] = 1 }
    { seen[$0] = 1; if (!($0 in known)) print "NEW " $0 } END { for (f in known) if (!(f in seen)) print "GONE " f }'; }
# pyext: paths (on stdin) that are Python by their name (.py, .pyw)
pyext() { grep -E '\.pyw?$' || true; }
# localmods: Python file paths on stdin; "dir module" for each module importable from a file in dir, as Python finds it beside the script: a sibling file, or a
# directory beside it that holds Python (a package). A module elsewhere in the repo is not local to a file that does not sit beside it.
localmods() { while read -r f; do d=$(dirname "$f"); b=${f##*/}; b=${b%.pyw}; echo "$d ${b%.py}"; [ "$d" = . ] || echo "$(dirname "$d") ${d##*/}"; done | sort -u; }
# manifests: tracked paths (on stdin) that are package manifests
# (a requirements* directory, requirements*.txt or .in, constraints*.txt, pyproject.toml, uv.lock, poetry.lock, Pipfile*, setup.py, setup.cfg; package.json, its lock, yarn.lock)
manifests() { grep -E '(^|/)requirements[^/]*/|(^|/)(package(-lock)?\.json|yarn\.lock|requirements[^/]*\.(txt|in)|constraints[^/]*\.txt|pyproject\.toml|uv\.lock|poetry\.lock|Pipfile[^/]*|setup\.(py|cfg))$' || true; }

T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
cat > "$T/bad.py" <<'S'
import requests
from yaml import safe_load
import os, numpy as np
    import flask
try:
    import tomli
except ImportError:
    pass
x = 1; import requests2
y = __import__("numpy2").thing
z = importlib.import_module("pandas")
w = importlib.import_module(name)
import b
S
cat > "$T/good.py" <<'S'
import os, sys
import json as j
from collections.abc import Mapping
from . import sibling
from .sibling import thing
from __future__ import annotations
import mylocal
# import requests (a comment); import requests2
import importlib
m = importlib.import_module(".sibling", __package__)
x = "import requests inside a string, not at a line start"
S
mkdir -p "$T/a/b"; printf 'bad.py\ngood.py\nmylocal.py\na/b/helper.py\n' | localmods > "$T/local.txt"   # b is a package under a/, not beside bad.py
printf 'bad.py requests\nbad.py gone\n' > "$T/allow.txt"
printf 'package.json\nvendor/x/package.json\nweb/package-lock.json\nci/requirements-dev.txt\ndocs/requirements.md\npyproject.toml\nsetup.py\nlib/Pipfile\nok/main.go\nrequirements/base.txt\nci/requirements.in\nconstraints.txt\nuv.lock\npoetry.lock\nlib/Pipfile.dev\nsetup.cfg\n' > "$T/paths.txt"
nnew=$(printf 'ci/fake/vault.py\nci/new_tool.py\n' | unknown $'ci/fake/vault.py\nci/ported.py' | grep -cE '^(NEW ci/new_tool.py|GONE ci/ported.py)$' || true)
npy=$(printf 'x/a.pyw\nx/b.py\nx/c.go\nx/d.pyc\n' | pyext | wc -l)
nbad=$(cd "$T" && foreign "$STD" local.txt bad.py | wc -l); ngood=$(cd "$T" && foreign "$STD" local.txt good.py | wc -l)
nman=$(manifests < "$T/paths.txt" | grep -vc '^vendor/' || true)
sp=$(cd "$T" && foreign "$STD" local.txt bad.py | split_allowed allow.txt)   # requests is allowed (9 hits left of 10), "gone" is stale
nhit=$(grep -c '^HIT' <<<"$sp" || true); nstale=$(grep -c '^STALE bad.py gone$' <<<"$sp" || true)
[ "$nnew" = 2 ] && [ "$npy" = 2 ] && [ "$nbad" = 10 ] && [ "$ngood" = 0 ] && [ "$nman" = 13 ] && [ "$nhit" = 9 ] && [ "$nstale" = 1 ] || {
  echo "py-stdlib-only: the gate is broken (new and gone files $nnew of 2, Python by name $npy of 2, bad sample hits $nbad of 10, good sample hits $ngood of 0, manifests $nman of 13,"\
    "hits after the allow file $nhit of 9, stale entries $nstale of 1)"; exit 1; }

# the tree
mapfile -t all < <(git ls-files | grep -v '^vendor/')
mapfile -t py < <({ printf '%s\n' "${all[@]}" | pyext; printf '%s\n' "${all[@]}" | tr '\n' '\0' | xargs -0 awk 'FNR == 1 { if ($0 ~ /^#!.*python/) print FILENAME; nextfile }'; } | sort -u)
printf '%s\n' "${py[@]}" | localmods > "$T/repo-local.txt"
res=$(foreign "$STD" "$T/repo-local.txt" "${py[@]}" | split_allowed "$ALLOW" || true)
man=$(printf '%s\n' "${all[@]}" | manifests)
rc=0
fl=$(printf '%s\n' "${py[@]}" | unknown "$KNOWN"$'\n'"$SHIPPED")
new=$(grep '^NEW ' <<<"$fl" | cut -c5- || true); gone=$(grep '^GONE ' <<<"$fl" | cut -c6- || true)
[ -z "$new" ] || { echo "py-stdlib-only: a new Python file (no new Python: write it in Go; the list in this gate may only shrink):"; echo "$new"; rc=1; }
[ -z "$gone" ] || { echo "py-stdlib-only: the list of known Python files names a file that is gone (remove its line):"; echo "$gone"; rc=1; }
hits=$(grep '^HIT ' <<<"$res" | cut -c5- || true); stale=$(grep '^STALE ' <<<"$res" | cut -c7- || true)
[ -z "$hits" ] || { echo "py-stdlib-only: a Python file imports a module that is neither of the standard library nor of this repo (file:line:module):"; echo "$hits"; rc=1; }
[ -z "$stale" ] || { echo "py-stdlib-only: ci/gates/py-stdlib-only.allow names an import that is not there any more (remove the entry):"; echo "$stale"; rc=1; }
[ -z "$man" ] || { echo "py-stdlib-only: a package manifest outside vendor/ (no pip, no npm on the box):"; echo "$man"; rc=1; }
exit $rc
