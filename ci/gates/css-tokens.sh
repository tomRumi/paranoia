#!/usr/bin/env bash
# The design tokens stay the one source of sizes (web/README.md). Two rules over the product's own CSS, templates, Go and JS (vendored files, tests, ci/ and docs/ are not read):
#   1. no font size in px, anywhere: text follows the reader's own size. Use a --fs-* token (or rem).
#   2. every other px value is counted per file and held to ci/css-px.txt: more is red (use a token), fewer is red until the list is lowered, so it never grows back.
#      Not counted: borders, outlines, shadows and media queries.
# Shown able to fail: a copy of web/ gets one px font size in a CSS file, one inline in a template and one px padding in app.css; each must be found.
# usage: ci/gates/css-tokens.sh            the gate
#        ci/gates/css-tokens.sh --list     print the list as it is now (after removing px values: > ci/css-px.txt)
set -euo pipefail; cd "$(dirname "$0")/../.."
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
cat > "$T/scan.py" <<'PY'
import os, re, sys
root, listed, mode = sys.argv[1], sys.argv[2], sys.argv[3]
FONT = re.compile(r'(?:font-size|(?<![-\w])font|--fs-[\w-]+)\s*[:=]\s*(?!["\']?\s*[;}])[^;}{<>\n]*?\d(?:\.\d+)?px|\bfontSize\s*[:=]\s*["\'`]?\d[\d.]*(?:px)?["\'`,;\s}]|\bfont-size=["\']\d+(?:px)?["\']')
COMMENT = {'.css': r'/\*.*?\*/', '.html': r'<!--.*?-->|\{\{/\*.*?\*/\}\}|/\*.*?\*/', '.js': r'/\*.*?\*/|(?m:^\s*//[^\n]*)', '.go': r'(?m:^\s*//[^\n]*)'}
UNCOUNTED = re.compile(r'@media[^{]*|(?<![-\w])(?:border|outline|box-shadow|text-shadow|--s-[\w]+)(?:-[a-z]+)*\s*:\s*[^;}"\'`]*')
PX = re.compile(r'(?<![\w.])-?\d*\.?\d+px\b')
def files():
    for d, dirs, names in os.walk(root):
        rel = os.path.relpath(d, root)
        dirs[:] = sorted(x for x in dirs if not x.startswith('.') and x not in ('vendor', 'node_modules', 'testdata') and not (rel == '.' and x in ('ci', 'docs', 'bin')))
        for n in sorted(names):
            ext = os.path.splitext(n)[1]
            if ext in COMMENT and '.min.' not in n and not n.startswith('bootstrap') and not n.endswith('_test.go'):
                yield os.path.normpath(os.path.join(rel, n)), os.path.join(d, n), ext
bad, counts = [], {}
for rel, path, ext in files():
    text = open(path, encoding='utf-8', errors='replace').read()
    # comments are blanked, not dropped: the line numbers stay
    text = re.sub(COMMENT[ext], lambda m: '\n' * m.group(0).count('\n'), text, flags=re.S)
    for m in FONT.finditer(text):
        bad.append('%s:%d: a font size in px: %s' % (rel, text.count('\n', 0, m.start()) + 1, m.group(0).strip()))
    n = len(PX.findall(UNCOUNTED.sub('', FONT.sub('', text))))
    if n:
        counts[rel] = n
if mode == '--list':
    for f in sorted(counts):
        print(counts[f], f)
    sys.exit(0)
want = {}
for line in open(listed):
    if line.strip() and not line.startswith('#'):
        n, f = line.split(None, 1)
        want[f.strip()] = int(n)
for f in sorted(set(counts) | set(want)):
    have, allowed = counts.get(f, 0), want.get(f, 0)
    if have > allowed:
        bad.append('%s: %d px values, ci/css-px.txt allows %d: use a token (app.css :root)' % (f, have, allowed))
    elif have < allowed:
        bad.append('%s: %d px values, ci/css-px.txt still says %d: lower it (ci/gates/css-tokens.sh --list)' % (f, have, allowed))
print('\n'.join(bad))
sys.exit(1 if bad else 0)
PY
[ "${1:-}" != --list ] || { python3 -I "$T/scan.py" . ci/css-px.txt --list; exit 0; }
grep -v '^#' ci/css-px.txt > /dev/null || { echo "css-tokens: ci/css-px.txt is missing or empty"; exit 1; }
fault() { # FILE TEXT WORDS : a copy of web/ with TEXT added to FILE must be refused with WORDS
  rm -rf "$T/copy"; mkdir "$T/copy"; cp -r web "$T/copy/"
  # counted from the copy before the fault, not from ci/css-px.txt: a px value taken out of the tree must reach the check below
  python3 -I "$T/scan.py" "$T/copy" - --list > "$T/web-px.txt"; printf '%s\n' "$2" >> "$T/copy/$1"
  if python3 -I "$T/scan.py" "$T/copy" "$T/web-px.txt" check > "$T/out"; then echo "css-tokens: the gate is broken: it passed '$2' in $1"; exit 1; fi
  grep -q -- "$3" "$T/out" || { echo "css-tokens: the gate is broken: '$2' in $1 was not reported as '$3':"; cat "$T/out"; exit 1; }
}
fault web/static/theme.css '.x{font-size:13px}' 'theme.css:[0-9]*: a font size in px'
fault web/core/templates/layout.html '<p style="font-size:12px">x</p>' 'layout.html:[0-9]*: a font size in px'
fault web/static/app.css '.x{padding:7px}' 'app.css: .* allows'
python3 -I "$T/scan.py" . ci/css-px.txt check || { echo "css-tokens: see above (web/README.md, Design tokens)"; exit 1; }
echo "css-tokens ok"
