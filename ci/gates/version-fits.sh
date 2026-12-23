#!/usr/bin/env bash
# ci/gates/version-fits.sh [BASE] : a pull request to main has the version number its size asks for (the owner's rule, 2026-12-23; docs/testing.md, "Versions"):
#   one module changed      the third number goes up by itself (ops/version.sh), VERSION stays
#   several modules changed VERSION goes to the next minor (2.1 to 2.2)
#   a new major             only by hand, and always to X.0
# A module is a feature of ci/features.yaml whose own code changed (ci/features/features.py: documents, tests and the CI rig count for none). BASE: MERGE_GATES_BASE, default origin/main.
# It also says whether the release needs a test on a freshly installed machine: always for X.0, else when what installs or migrates changed. Not a finding, a line to read.
# --files VERSION_BEFORE VERSION_AFTER FILE... judges a given list instead (the self-test below runs it on every start).
set -euo pipefail; cd "$(dirname "$0")/../.."
judge() { python3 -I - "$@" <<'P'
import importlib.util, re, sys
s = importlib.util.spec_from_file_location('f', 'ci/features/features.py'); f = importlib.util.module_from_spec(s); s.loader.exec_module(f)
before, after, files = sys.argv[1], sys.argv[2], sys.argv[3:]
doc = f.load(); ents = f.entries(doc)
mods = sorted({o[1] for p in files for o in [f.owner(ents, p)] if o and o[1] in doc['features'] and o[2] == 'code'})
num = lambda v: tuple(int(x) for x in v.split('.')) if re.fullmatch(r'\d+\.\d+', v) else None
b, a = num(before), num(after)
def out(bad, text): print(('FAIL version-fits: ' if bad else 'version-fits ok: ') + text); sys.exit(bad)
if not a or not b: out(1, f'VERSION is {after!r}, before {before!r}: it must be major.minor')
names = ', '.join(mods) or 'none'
if a == b and len(mods) > 1: out(1, f'{len(mods)} modules changed ({names}), and VERSION is still {after}. Several modules are a new minor: write {b[0]}.{b[1] + 1} into VERSION')
if a != b and a not in ((b[0], b[1] + 1), (b[0] + 1, 0)): out(1, f'VERSION goes from {before} to {after}; the next is {b[0]}.{b[1] + 1}, or {b[0] + 1}.0 for a new major')
inst = sorted({p.split('/')[0] + '/' + p.split('/')[1] if p.startswith('ops/') else p.split('/')[0] + '/' for p in files if re.match(r'(migrations|seed|images|harness|connectors)/|ops/(install|instance|box|deploy|release|pins|openbao|forgejo|units|nightly|backup)', p)})
need = 'always for a new major' if a[0] > b[0] else ('yes, ' + ', '.join(inst[:6]) + ' changed') if inst else 'no'
out(0, f'VERSION {after}, modules changed: {names}; test on a fresh machine: {need}')
P
}
[ "${1:-}" != --files ] || { shift; judge "$@"; exit; }
want() { local rc=0 o; o=$(judge "${@:3}") || rc=$?; [ $rc = "$1" ] && grep -q -- "$2" <<<"$o" || { echo "FAIL version-fits (its own test, ${*:3}): $o"; exit 1; }; }
want 0 'fresh machine: no'        2.1 2.1 web/screens/chat/chat.go docs/testing.md
want 1 'write 2.2 into VERSION'   2.1 2.1 web/screens/chat/chat.go web/screens/runs/runs.go
want 0 'VERSION 2.2'              2.1 2.2 web/screens/chat/chat.go web/screens/runs/runs.go
want 1 'the next is 2.2, or 3.0'  2.1 2.3 web/screens/chat/chat.go
want 0 'always for a new major'   2.9 3.0 web/screens/chat/chat.go
want 0 'yes, migrations/'         2.1 2.1 migrations/0750_agent_model_family.sql
base=${1:-${MERGE_GATES_BASE:-origin/main}}
mb=$(git merge-base "$base" HEAD 2>/dev/null) || { echo "version-fits ok: no base $base here, nothing to compare"; exit 0; }
mapfile -t files < <(git diff --name-only "$mb" HEAD)
[ ${#files[@]} -gt 0 ] || { echo "version-fits ok: nothing changed against $base"; exit 0; }
judge "$(git show "$mb:VERSION" | tr -d '[:space:]')" "$(tr -d '[:space:]' < VERSION)" "${files[@]}"
