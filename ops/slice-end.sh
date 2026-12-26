#!/usr/bin/env bash
# The slice-end procedure, from the Mac, in this order. Stops at the first red step. Needs: a committed tree, the box's names (ops/box-env.sh), the tailnet.
#  1 clean tree   2 sync (2b hms built at the pin for CI)   3 ci/run-all slice on the box through its unit (ao_ci halves: checks, every ci/features suite script, in two lanes and then the engine lane alone; the full form is the nightly)   4 every root half (ci/box/run.sh all)
#  5 deploy is part of the root halves (M0.2/M0.3 build and deploy)   6 revision check: running app = deployed = source = HEAD   7 outside systems observed: each project's site works for a visitor, the owner instance answers (ops/outside-observed.sh)
set -uo pipefail; cd "$(dirname "$0")/.."; . ops/box-env.sh
step() { echo; echo "=== slice-end: $*"; }
step 1 clean tree; [ -z "$(git status --porcelain --untracked-files=normal | grep -v ' REVISION$')" ] || { echo "commit first"; exit 1; }
step 2 sync; ops/sync.sh || exit 1
step 2b "the CI instance's own hms (the source at the pin from the Mac's checkout, built by root on the box; the M4 items and P3b need it)"; ops/hms-sync.sh && ci/box/run.sh memory-ci || { echo "memory-ci RED"; exit 1; }
step 3 "ci/run-all slice as ao_ci, through ao-ci-slice.service (the full form is the nightly workflow, if enabled, or by hand)"; ssh "$BOX_CI" 'export XDG_RUNTIME_DIR=/run/user/$(id -u); install -m 0644 /srv/ao_ci/src/ops/units/ao-ci-slice.service /srv/ao_ci/.config/systemd/user/ao-ci-slice.service; install -m 0644 /srv/ao_ci/src/ops/units/ao-ci.service /srv/ao_ci/.config/systemd/user/ao-ci.service; systemctl --user daemon-reload; systemctl --user start ao-ci-slice.service; cat /srv/ao_ci/data/last-run.json' | tee /tmp/slice-end-runall.json
python3 - /tmp/slice-end-runall.json "$(git rev-parse HEAD)" <<'PY' || { echo "run-all RED"; exit 1; }
import json, sys
try: d = json.load(open(sys.argv[1]))
except Exception as e: print(f"run-all: no result file of this run ({e}): RED"); sys.exit(1)
if d.get("revision") != sys.argv[2]: print(f"run-all: the result is for revision {d.get('revision')}, not HEAD {sys.argv[2]}: no result for this revision: RED"); sys.exit(1)
if d.get("ok") is not True:
    red = sorted(k for k, v in d.get("results", {}).items() if v is not True and v != "not-run")
    print("run-all: finished for this revision, NOT ok. Red items: " + (", ".join(red) or "none") + " (their logs: /srv/ao_ci/data/out-<item>.log on the box)")
    for k in red:
        if k in d.get("skipped", {}): print(f"  {k}: {d['skipped'][k]}")
    if d.get("changed"): print("  " + d["changed"])
    sys.exit(1)
PY
step 4 "root halves: ci/box/run.sh all"; ci/box/run.sh all || { echo "root halves RED"; exit 1; }
step 6 "revision check"; ops/revision-check.sh || exit 1
step 7 "outside systems observed (read-only: every project site, and the owner instance healthz + board page)"; ops/outside-observed.sh || { echo "outside systems RED"; exit 1; }
echo; echo "SLICE-END RESULT: all green (run-all + root halves + no drift + outside systems work)"
