#!/usr/bin/env bash
# ci/harness-bench/grade-selftest.sh : the T4 docs check against a known-bad answer (the scratch repo as it is: the stale claim still there) and a known-good one (the claim corrected, "Factory active"
# said to stop work), so a grader or fixture that cannot be satisfied is caught before a real model is blamed. Needs only python3. Exit 0 when the check tells the two apart.
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/owner.sh; [ -n "$OWNER_CFG" ] || { echo "NOT RUN  the bench grader's self-test: $NO_OWNER_CFG"; exit 0; }; B=$OWNER_CFG/bench; T=$(mktemp -d); trap 'find "$T" -delete' EXIT
mkdir "$T/good" "$T/bad"; cp -r "$B/base/." "$T/good/"; cp -r "$B/base/." "$T/bad/"
python3 - "$T/good/docs/factory-gui-walkthrough-2026-11-03.md" <<'PY'
import sys; p = sys.argv[1]; s = open(p).read()
assert "Disabling it stops all agents" in s, "the fixture lost the stale claim the task tells the agent to correct"
open(p, "w").write(s.replace("Disabling it stops all agents.", 'Disabling it only stops new events arriving. To stop work on a project, switch its "Factory active" attribute off.'))
PY
# known-good, wrapped: the same correct sentence broken across two lines (what Pi wrote); known-bad, silent: the stale claim removed and nothing said about "Factory active"
mkdir "$T/wrapped" "$T/silent"; cp -r "$B/base/." "$T/wrapped/"; cp -r "$B/base/." "$T/silent/"
python3 - "$T/wrapped/docs/factory-gui-walkthrough-2026-11-03.md" "$T/silent/docs/factory-gui-walkthrough-2026-11-03.md" <<'PY'
import sys
w, q = sys.argv[1:3]; s = open(w).read(); o = "Disabling it stops all agents."
open(w, "w").write(s.replace(o, 'Disabling it stops new events only; to stop agents\nuse the project attribute "Factory active".'))
open(q, "w").write(s.replace(o, "Disabling it stops new events only."))
PY
r() { WORK=$1 PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=$B/checks python3 "$B/checks/check_t4.py" docs 2>&1 | tail -n 1; }
bad=$(r "$T/bad"); good=$(r "$T/good"); wrapped=$(r "$T/wrapped"); silent=$(r "$T/silent"); echo "known-bad (stale): $bad"; echo "known-bad (silent): $silent"; echo "known-good: $good"; echo "known-good (wrapped): $wrapped"
F='RESULT {"docs": false}'; Tr='RESULT {"docs": true}'; [ "$bad" = "$F" ] && [ "$silent" = "$F" ] && [ "$good" = "$Tr" ] && [ "$wrapped" = "$Tr" ] && echo "PASS the T4 docs check fails the stale doc and passes the corrected one" || { echo "FAIL the T4 docs check does not tell them apart"; exit 1; }
