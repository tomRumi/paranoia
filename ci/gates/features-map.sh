#!/usr/bin/env bash
# The feature map holds (ci/features.yaml): every tracked path belongs to exactly one of the 13 features, every entry names a file, no entry is listed twice, every suite script is listed once and exists.
# Every list key is there and no key is there twice (the file merges by union, .gitattributes). Shown able to fail on planted maps.
# Nothing else is mechanical: whether a feature's tests still match its behaviour is the reviewer's call.
set -euo pipefail; cd "$(dirname "$0")/../.."
python3 -I - <<'PY'
import contextlib, io, sys
sys.path.insert(0, 'ci/features'); import features
text = open(features.MAP).read()
features.tracked = lambda: []  # no sample needs the files, and matching every file takes seconds a sample
def says(t, want):
    out = io.StringIO()
    try:
        with contextlib.redirect_stdout(out):
            features.check(features.parse(t), t)
    except SystemExit as e:
        out.write(str(e))
    if want not in out.getvalue():
        sys.exit('features-map: the gate is broken (a planted map did not give %r: %s)' % (want, out.getvalue()[:300]))
def plant(old, new):
    if old not in text:
        sys.exit('features-map: the gate is broken (its sample line is gone: %r)' % old)
    return text.replace(old, new, 1)
says(plant('\n  - docs/\n', '\n  - docs/\n  - docs/\n'), 'listed twice: docs/')
says(plant('\n  - docs/\n', '\n  - docs/\n  - no/such/file\n'), 'names no tracked file: no/such/file')
says(plant('    ui_tests:\n', '    ui_tests:\n    ui_tests:\n'), 'is there twice')
says(plant('      nightly:\n', ''), 'lacks the key nightly')
says(plant('    ui_tests:\n', '    ui_tests: []\n'), 'a [a, b] list')
PY
python3 -I ci/features/features.py check
