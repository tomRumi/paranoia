#!/usr/bin/env bash
# Every mutant of the engine and the broker still fits the code: the text it replaces is in the file it names. A change that moves a rule leaves its mutant behind, and the engine suite
# runs a sample of 6, so a stale one stayed unseen until it was drawn, 70 minutes into a run (2026-12-24: seven of 145, moved by two merges). This says it in a second, for all of them.
# Shown able to fail: a copy of the list with one text changed must be refused.
set -euo pipefail; cd "$(dirname "$0")/../.."
python3 -I - <<'PY'
import importlib.util, os, sys
sys.dont_write_bytecode = True
def load(path):
    sys.path.insert(0, 'ci/engine')
    spec = importlib.util.spec_from_file_location(os.path.basename(path)[:-3], path)
    m = importlib.util.module_from_spec(spec); spec.loader.exec_module(m)
    return m.M
def stale(mutants):
    out = []
    for m in mutants:
        text = open(m[1]).read() if os.path.exists(m[1]) else ''
        if m[2] not in text: out.append(f'{m[0]}: its text is not in {m[1]}')
    return out
bad = 0
for path in ('ci/engine/mutate.py', 'ci/broker/mutants.py'):
    ms = load(path)
    first = ms[0]
    if len(ms) < 10 or not stale([(first[0], first[1], first[2] + ' moved', first[3])]):
        print('mutants-fit: the gate is broken'); sys.exit(1)
    for s in stale(ms): print(f'{path}: {s}'); bad += 1
if bad: print('mutants-fit: point each at where the rule lives now, then see it killed (python3 ci/engine/mutate.py ID)'); sys.exit(1)
print('mutants-fit ok')
PY
