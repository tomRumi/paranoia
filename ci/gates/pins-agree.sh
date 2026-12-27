#!/usr/bin/env bash
# ci/gates/pins-agree.sh : a version or digest that is written outside ops/pins.txt says the same as ops/pins.txt, and each pinned image names its version in a comment "# IMG_X: ..." or in the
# comment line above it (a digest alone tells nobody, and no check, how old it is).
set -euo pipefail; cd "${1:-$(dirname "$0")/../..}"
python3 -I - <<'P'
import re, sys
pins = open('ops/pins.txt').read(); v = dict(re.findall(r'^([A-Z0-9_]+)=(\S+)', pins, re.M)); bad = []
for f in ('.forgejo/workflows/smoke.yml', '.github/workflows/check.yml'):
    for img in re.findall(r'image:\s*(\S*golang\S*)', open(f).read()):
        if img != v['IMG_GOLANG']: bad.append(f'{f}: {img} is not IMG_GOLANG of ops/pins.txt')
    for img in re.findall(r'image:\s*(\S*postgres\S*)', open(f).read()):
        if img != v['IMG_PG']: bad.append(f'{f}: {img} is not IMG_PG of ops/pins.txt')
got = re.findall(r'docker://(\S*gitleaks\S*)', open('.forgejo/workflows/smoke.yml').read())
if got != [v.get('IMG_GITLEAKS')]: bad.append(f'.forgejo/workflows/smoke.yml: the gitleaks image {got} is not IMG_GITLEAKS of ops/pins.txt')
above = re.search(r'^(#.*)\nIMG_GITLEAKS=', pins, re.M)
if not above or v['GITLEAKS_VERSION'] not in re.findall(r'\d+\.\d+\.\d+', above[1]): bad.append('ops/pins.txt: the comment of IMG_GITLEAKS does not name GITLEAKS_VERSION')
smoke = open('.forgejo/workflows/smoke.yml').read()
got = re.findall(r'docker://(\S*jqlang\S*)', smoke)
if got != [v.get('IMG_JQ')]: bad.append(f'.forgejo/workflows/smoke.yml: the jq image {got} is not IMG_JQ of ops/pins.txt')
if v.get('JQ_SHA256', '?') not in smoke or 'jq-' + v.get('JQ_VERSION', '?') not in smoke: bad.append('.forgejo/workflows/smoke.yml: the jq check does not name JQ_SHA256 and jq-JQ_VERSION of ops/pins.txt')
above = re.search(r'^(#.*)\nIMG_JQ=', pins, re.M)
if not above or v.get('JQ_VERSION') not in re.findall(r'\d+\.\d+\.\d+', above[1]): bad.append('ops/pins.txt: the comment of IMG_JQ does not name JQ_VERSION')
for f, name, key in (('DEPENDENCIES.md', 'Go', 'GO_VERSION'), ('DEPENDENCIES.md', 'OpenBao', 'OPENBAO_VERSION'), ('docs/architecture.md', 'OpenBao', 'OPENBAO_VERSION')):
    for got in re.findall(name + r' (\d+\.\d+\.\d+)', open(f).read()):
        if got != v[key]: bad.append(f'{f}: {name} {got}, but {key} is {v[key]}')
if 'golang:' + v['GO_VERSION'] + '-' not in pins: bad.append('ops/pins.txt: the comment of IMG_GOLANG does not name GO_VERSION')
for k in ('OPENBAO', 'FORGEJO', 'RUNNER'):
    if v[k + '_VERSION'] not in v[k + '_URL']: bad.append(f'ops/pins.txt: {k}_URL is not of {k}_VERSION')
lines = pins.split('\n')
for i, l in enumerate(lines):
    m = re.match(r'(\w+)=\S+@sha256:', l)
    if m and not (i and lines[i-1].startswith('#') and re.search(r'\d+\.\d+', lines[i-1])): bad.append(f'ops/pins.txt: {m[1]} has no comment above it that names its version')
print('\n'.join('pins-agree: ' + b for b in bad) or 'pins-agree ok'); sys.exit(bool(bad))
P
