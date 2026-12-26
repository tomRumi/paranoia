#!/usr/bin/env bash
# Gate: no value of one particular box in the tree, so the tree can be published as it is. A box's own values (its addresses, names, accounts, sites) belong in that box's config
# (instance.env, the GUI, an ssh config), never in Paranoia; examples use the reserved ones: example.org/.com/.net/.test, 192.0.2.x, 198.51.100.x, 203.0.113.x, owner-example.
# Read: every tracked file outside vendor/ (its path and its text). Refused:
#   - a tailnet address: 100.64.0.0/10 (CGNAT, where Tailscale gives out addresses) outside 100.64.x.x and 100.100.x.x, the two this tree uses as examples of the private range;
#   - a tailnet name: <word>-<word>.ts.net or tail<hex>.ts.net (MagicDNS), unless it holds "example";
#   - an address at a personal mail service (gmail, outlook, proton and the like);
#   - a home directory other than the containers' /home/agent: /home/<user>, /Users/<user>;
#   - a private name or address: a word (a run of [a-z0-9], lower-cased), two of them joined by - or _, or an IPv4 literal whose sha256 starts with a line of HASHES below (the box's public address too). The list holds hashes, not the names, so this public file does not
#     list what it keeps out (a short name can be guessed from its hash: this hides nothing secret, it only keeps the names out of plain sight). To add a name: bash ci/gates/private-values.sh --hash <word or address>, and paste the line it prints.
# Shown able to fail: each rule must refuse a planted sample before the tree is read (samples are built at run time, so this file holds none).
set -euo pipefail; cd "$(dirname "$0")/../.."
if [ "${1:-}" = --hash ]; then printf '%s\n' "$(printf %s "${2:?a word}" | tr 'A-Z' 'a-z' | sha256sum | cut -c1-16)"; exit 0; fi
python3 -I - <<'PY'
import hashlib, os, re, subprocess, sys
HASHES = set('''
b6a553d7f598f85d 6a4356cf87f691fe e66a3114f6a5ae39 ec05006f2f38f719 d7fbc18cce916cd9
bf305920d6b05abd fb509b02fa6426db 53a78fd01663f292 64dfdb3f341ccb81 9790b8f4a5994bc8
112d4599f392c7bc e4b831c0e62bba8b e1608f75c5d7813f 8e429e00afc945fc 8e49285de34ec22a
b0e91ff3701a6071 c49dac59d12f7a99 481a35cf80310904 553fcecaba79c44b 8fbd985d2368c3a1
f8f03d63ece00f54 c8025dc4534e0f87 9a89e46db1503caf
'''.split())
RULES = [
    ('tailnet address', re.compile(r'(?<![\d.])100\.(?!100\.)(6[5-9]|[7-9]\d|1[01]\d|12[0-7])\.\d{1,3}\.\d{1,3}(?![\d])')),
    ('tailnet name', re.compile(r'\b(?![\w-]*example)([a-z0-9]+(-[a-z0-9]+)+|tail[0-9a-f]{4,})\.ts\.net\b', re.I)),
    ('personal mail address', re.compile(r'[\w.%+-]+@(gmail|googlemail|yahoo|hotmail|outlook|live|icloud|me|proton|protonmail|pm|gmx|aol|mail|yandex)\.[a-z]{2,}\b', re.I)),
    ('home directory', re.compile(r'(?<![\w.])(/home/(?!agent\b)[a-z_][a-z0-9_-]*|/Users/[A-Za-z][\w.-]*)')),
]
def h(word): return hashlib.sha256(word.encode()).hexdigest()[:16]
def scan(name, text):
    out = []
    for i, line in enumerate(text.splitlines(), 1):
        for what, rx in RULES:
            if rx.search(line): out.append(f'{name}:{i}: {what}')
        for w in set(re.findall(r'[a-z0-9]+', line.lower())) | set(re.findall(r'(?<![a-z0-9])(?=([a-z0-9]+[-_][a-z0-9]+))', line.lower())) | set(re.findall(r'(?<![\d.])\d{1,3}(?:\.\d{1,3}){3}(?![\d.])', line)):
            if h(w) in HASHES: out.append(f'{name}:{i}: private name (hash {h(w)})')
    return out
# shown able to fail: one sample per rule, and a hashed name (with its hash put in for the test)
s = {'100.' + '95.1.2', 'box.' + 'red-blue.ts' + '.net', 'someone@' + 'gmail.com', '/ho' + 'me/someone/x', 'sample' + 'private', 'x-pair' + '_private.y'}
HASHES |= {h('sample' + 'private'), h('pair' + '_private')}
for x in sorted(s):
    if not scan('sample', x): sys.exit(f'private-values: the sample {x!r} passed: a rule is broken')
for x in ('100.64.0.1', '100.100.100.100', 'box.example-net.ts.net', 'bot@example.org', '/home/agent/x', '192.0.2.10'):
    if scan('sample', x): sys.exit(f'private-values: the allowed sample {x!r} was refused: a rule is too wide')
HASHES -= {h('sample' + 'private'), h('pair' + '_private')}
try: files = subprocess.run(['git', 'ls-files', '-z'], capture_output=True, check=True).stdout.decode().split('\0')
except Exception: files = [os.path.relpath(os.path.join(d, f)) for d, _, fs in os.walk('.') if '/.git' not in d + '/' for f in fs]
bad = []
for f in files:
    if not f or f.startswith('vendor/') or not os.path.isfile(f): continue
    bad += scan(f + ' (path)', f)
    data = open(f, 'rb').read()
    if b'\0' in data[:8192]: continue
    bad += scan(f, data.decode('utf-8', 'replace'))
if bad:
    print('\n'.join(bad)); print("private-values: the values above belong to one box: put them in that box's config, or use a reserved example"); sys.exit(1)
print('private-values ok')
PY
