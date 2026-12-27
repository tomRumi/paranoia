#!/usr/bin/env bash
# The three lists every card adds to (ci/imports.txt, ci/features.yaml, ci/gates/root-run.txt) merge without a conflict and without losing or moving a line (.gitattributes, merge=union).
# Two cards are planted on a throwaway copy of this tree, each adding at the same places, the first entry of an empty list among them, and merged both ways by `git merge` in a working
# copy and by ops/git/gitsync.sh update on a bare repository; the gates then read the merged lists. merge=union stands on these three files only. Shown able to fail: without the rule
# the same two cards conflict.
set -euo pipefail; cd "$(dirname "$0")/../.."; here=$PWD
union=$({ git grep --untracked -hE '^[^#].*merge=union' -- .gitattributes '*/.gitattributes' || true; } | awk '{print $1}' | sort | tr '\n' ' ')
[ "$union" = "ci/features.yaml ci/gates/root-run.txt ci/imports.txt " ] || { echo "lists-merge: merge=union stands on '$union', not on the three lists only: a union merge of anything else keeps both sides of a real conflict"; exit 1; }
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
git clone -q --shared "$here" "$T/w"
git ls-files -m -o --exclude-standard -z | while IFS= read -r -d '' f; do mkdir -p "$T/w/$(dirname "$f")"; cp -p "$f" "$T/w/$f"; done
cd "$T/w"; git add -A; git commit -q --allow-empty -m tree; git branch base
# card a|b: its own files, and one line each at the places the other card writes too
cat > "$T/card.py" <<'PY'
import os, sys
c = sys.argv[1]
def add(path, after, line):
    lines = open(path).read().split('\n')
    i = after(lines)
    lines.insert(i + 1, line)
    open(path, 'w').write('\n'.join(lines))
def entry(feature, kind, key, value):
    def end(lines):
        i = lines.index('  %s:' % feature)
        if kind:
            i = lines.index('    %s:' % kind, i)
        pad = '      ' if kind else '    '
        i = lines.index(pad + key + ':', i)
        while lines[i + 1].startswith(pad + '  - '):
            i += 1
        return i
    add('ci/features.yaml', end, ('        - ' if kind else '      - ') + value)
def new(path):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    open(path, 'w').write('#!/usr/bin/env bash\n')
    return path
entry('projects', None, 'code', new('ci/zz-%s.txt' % c))                                          # the same list, not empty
entry('workflows', None, 'ui_tests', new('ci/zz-first-%s.js' % c))                                # both add the first entry of an empty list
entry('tools', 'backend', 'nightly' if c == 'a' else 'change', new('ci/features/tools/zz-%s.sh' % c))   # an empty list and the list above it
if c == 'a':
    entry('cards', 'backend', 'go', './pkg/blockfix')
else:
    entry('cards', 'backend', 'change', new('ci/features/cards/zz-b.sh'))
add('ci/imports.txt', lambda l: l.index('pkg/cut'), 'pkg/cut agent_orchestrator/pkg/%s' % {'a': 'redact', 'b': 'naive'}[c])
add('ci/gates/root-run.txt', lambda l: len(l) - 2, new('ci/real/zz-root-%s.sh' % c))
PY
for c in a b; do git checkout -q -b "$c" base; python3 -I "$T/card.py" "$c"; git add -A; git commit -qm "card $c"; done
# the merged lists hold both cards' lines, each under its own key
cat > "$T/held.py" <<'PY'
import sys
sys.path.insert(0, 'ci/features'); import features
f = features.load()['features']
want = [(f['projects']['code'], ['ci/zz-a.txt', 'ci/zz-b.txt']), (f['workflows']['ui_tests'], ['ci/zz-first-a.js', 'ci/zz-first-b.js']),
        (f['tools']['backend']['nightly'], ['ci/features/tools/zz-a.sh']), (f['tools']['backend']['change'], ['ci/features/tools/zz-b.sh']),
        (f['cards']['backend']['go'], ['./pkg/blockfix']), (f['cards']['backend']['change'], ['ci/features/cards/zz-b.sh'])]
for got, lines in want:
    for l in lines:
        if (got or []).count(l) != 1:
            sys.exit('lists-merge: ci/features.yaml lost or moved %s: %s' % (l, got))
for path, lines in (('ci/imports.txt', ['pkg/cut agent_orchestrator/pkg/redact', 'pkg/cut agent_orchestrator/pkg/naive']), ('ci/gates/root-run.txt', ['ci/real/zz-root-a.sh', 'ci/real/zz-root-b.sh'])):
    have = open(path).read().split('\n')
    for l in lines:
        if have.count(l) != 1:
            sys.exit('lists-merge: %s lost or doubled %s' % (path, l))
PY
for pair in "a b" "b a"; do
  read -r ours theirs <<<"$pair"
  git checkout -q -B m "$ours"
  git merge -q --no-edit "$theirs" >"$T/out" 2>&1 || { echo "lists-merge: git merge of two cards' lists conflicts ($pair): $(tr '\n' ' ' <"$T/out")"; exit 1; }
  python3 -I "$T/held.py"
  rm -rf "$T/b.git"; git clone -q --bare --shared . "$T/b.git"
  git --git-dir="$T/b.git" update-ref refs/heads/main "$theirs"; git --git-dir="$T/b.git" update-ref refs/heads/card/X "$ours"
  bash "$here/ops/git/gitsync.sh" update "$T/b.git" card/X >"$T/out" 2>&1 || { echo "lists-merge: gitsync.sh update of two cards' lists fails ($pair): $(tr '\n' ' ' <"$T/out")"; exit 1; }
  [ "$(git --git-dir="$T/b.git" rev-parse 'card/X^{tree}')" = "$(git rev-parse 'm^{tree}')" ] || { echo "lists-merge: gitsync.sh update and git merge give different trees ($pair)"; exit 1; }
done
git checkout -q --detach m
python3 -I ci/features/features.py check >"$T/out" || { echo "lists-merge: the merged map is not green:"; cat "$T/out"; exit 1; }
bash ci/gates/root-from-release.sh --list >"$T/out"; [ "$(grep -c '^ci/real/zz-root-' "$T/out")" = 2 ] || { echo "lists-merge: the root-run list does not print both cards' scripts"; exit 1; }
bash ci/gates/root-from-release.sh >"$T/out" || { echo "lists-merge: root-from-release is red on the merged list:"; cat "$T/out"; exit 1; }
: >ci/gates/root-run.txt; ! bash ci/gates/root-from-release.sh >"$T/out" 2>&1 || { echo "lists-merge: root-from-release is green with an empty list"; exit 1; }
rm ci/gates/root-run.txt; ! bash ci/gates/root-from-release.sh >"$T/out" 2>&1 || { echo "lists-merge: root-from-release is green with no list"; exit 1; }
cp ci/imports.txt "$T/imports"; git checkout -q ci/gates/root-run.txt
cd "$here"
IMPORTS_LIST=$T/imports bash ci/imports.sh >"$T/out" 2>&1 || { echo "lists-merge: ci/imports.sh is red on the merged list:"; cat "$T/out"; exit 1; }
grep -v '^pkg/basecache agent_orchestrator/pkg/launcher$' "$T/imports" >"$T/red"; echo 'pkg/cut x.example/a x.example/b' >>"$T/red"
! IMPORTS_LIST=$T/red bash ci/imports.sh >"$T/out" 2>&1 && grep -q 'more than one import on a line.*pkg/cut' "$T/out" && grep -q 'pkg/basecache imports .*pkg/launcher, not allowed' "$T/out" ||
  { echo "lists-merge: ci/imports.sh does not name an unlisted import and two imports on a line:"; cat "$T/out"; exit 1; }
# without the rule the same cards conflict: the cases above test the rule, not git's luck
cd "$T/w"; git checkout -q -B m a; git rm -q .gitattributes; git commit -qm "no rule"
! git merge -q --no-edit b >/dev/null 2>&1 || { echo "lists-merge: the planted cards merge without the rule too, so this gate shows nothing"; exit 1; }
echo "lists-merge ok (two cards' additions to the three lists merge both ways, with git merge and gitsync.sh update)"
