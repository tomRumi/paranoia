#!/usr/bin/env bash
# ci/features/features.py reads the repo paths a Go package names (data_readers: a string literal "../../seed" or Join("..", "..", "ops")), so a change to such a file selects that package's tests.
# A path built a way that scan cannot see selects nothing, and the change merges untested. This gate fails on the ways it cannot see (grep level, Go files outside vendor/):
#   caller      runtime.Caller(   the file's own location, walked up to the repo
#   getwd       os.Getwd()        the working directory, walked up to the repo
#   root-helper a call of a function named like a repo-root helper (repoRoot, RepoRoot, projectRoot, moduleRoot, findRoot, repoDir), which hides the "../.." in another package
#   join-var    a Join( whose ".." follows a variable or a call, nested parentheses too (the scan reads a Join only from its leading "..")
#   dotdot-literal  a string literal with "/../" inside it, or a "../" literal that follows a "+": r + "/../../seed" (the scan reads a literal only from its leading "../")
# A reviewed exception goes in ci/gates/repo-path-readers.allow: one line "<file> <rule> # why the change still selects the right tests". Shown able to fail on a planted case (selftest below).
set -euo pipefail; cd "$(dirname "$0")/../.."
scan() { # ROOT_DIR ALLOWFILE : prints "file:line: rule: text" for each hit that is not allowed
  python3 -I - "$1" "$2" <<'PY'
import os, re, sys
root, allow = sys.argv[1], sys.argv[2]
ok = set()
for l in open(allow) if os.path.exists(allow) else []:
    l = l.split('#')[0].split()
    if len(l) == 2: ok.add(tuple(l))
RULES = [('caller', re.compile(r'\bruntime\.Caller\(')), ('getwd', re.compile(r'\bos\.Getwd\(\)')),
         ('root-helper', re.compile(r'\b(repoRoot|RepoRoot|projectRoot|moduleRoot|findRoot|repoDir)\('))]
LITS = re.compile(r'(\+\s*)?"((?:[^"\\]|\\.)*)"')
def args_of(line, i):
    """the text of a call's arguments from just after its "(", up to the matching ")" (nested parentheses counted) or the end of the line"""
    d = 1; j = i
    while j < len(line) and d:
        d += (line[j] == '(') - (line[j] == ')'); j += 1
    return line[i:j - 1] if d == 0 else line[i:]
def joinvar(line):
    for m in re.finditer(r'\b(?:filepath|path)\.Join\(', line):
        args = args_of(line, m.end())
        if '".."' in args and not args.lstrip().startswith('"..'): return True   # a call or variable before the ".." hides where it starts, however deep its parentheses; after a literal "../.." run is fine (the scan resolves the prefix)
    return False
def dotdot_literal(line):
    """a string literal the scan reads wrongly or not at all, in any call shape: "/../" inside a literal that does not start with "../", or a literal starting "../" that follows "+" (a variable before it)"""
    for m in LITS.finditer(line):
        lit = m.group(2)
        if lit.startswith('../'):
            if m.group(1): return True
        elif '/../' in lit: return True
    return False
bad = 0
for d, ds, fs in os.walk(root):
    ds[:] = [x for x in ds if x not in ('vendor', '.git', 'node_modules')]
    for f in fs:
        if not f.endswith('.go'): continue
        p = os.path.join(d, f); rel = os.path.relpath(p, root)
        for n, line in enumerate(open(p, errors='replace'), 1):
            code = line.split('//')[0]
            hits = [r for r, rx in RULES if rx.search(code)] + (['join-var'] if joinvar(code) else []) + (['dotdot-literal'] if dotdot_literal(code) else [])
            for r in hits:
                if (rel, r) not in ok:
                    print('%s:%d: %s: %s' % (rel, n, r, line.strip()[:120])); bad += 1
sys.exit(1 if bad else 0)
PY
}
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
mkdir -p "$T/pkg/x"; : > "$T/none"
printf 'package x\nimport "runtime"\nfunc f() { _, p, _, _ := runtime.Caller(0); _ = p }\n' > "$T/pkg/x/a.go"
scan "$T" "$T/none" >/dev/null && { echo "repo-path-readers: the gate does not see runtime.Caller"; exit 1; }
printf 'package x\nfunc f(r string) string { return filepath.Join(r, "..", "seed") }\n' > "$T/pkg/x/a.go"
scan "$T" "$T/none" >/dev/null && { echo "repo-path-readers: the gate does not see a Join with a variable"; exit 1; }
printf 'package x\nfunc f(r string) string { return filepath.Join(filepath.Dir(r), "..", "seed") }\n' > "$T/pkg/x/a.go"
scan "$T" "$T/none" >/dev/null && { echo "repo-path-readers: the gate does not see a Join with nested parentheses"; exit 1; }
printf 'package x\nfunc f(r string) string { return r + "/../../seed" }\n' > "$T/pkg/x/a.go"
scan "$T" "$T/none" >/dev/null && { echo "repo-path-readers: the gate does not see a concatenated ../ path"; exit 1; }
printf 'package x\nfunc f() string { return filepath.Join("..", "..", "seed") }\n' > "$T/pkg/x/a.go"
scan "$T" "$T/none" >/dev/null || { echo "repo-path-readers: the gate refuses a path the scan can see"; exit 1; }
printf 'package x\nfunc f(r string) string { return filepath.Join(r, "..", "seed") }\n' > "$T/pkg/x/a.go"; echo 'pkg/x/a.go join-var # test' > "$T/allow"
scan "$T" "$T/allow" >/dev/null || { echo "repo-path-readers: the allow file is not read"; exit 1; }
out=$(scan . ci/gates/repo-path-readers.allow) || { echo "$out"; echo "repo-path-readers: a Go file builds a repo path features.py cannot see; use a literal ../ path, or review it and list it in ci/gates/repo-path-readers.allow"; exit 1; }
echo "repo-path-readers ok"
