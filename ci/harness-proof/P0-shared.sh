#!/usr/bin/env bash
# M0.6 proof 0: the users of the shared fake provider cannot clobber each other. The fake has ONE scenario, ONE step counter and ONE record (rec.jsonl), and `ci/services.sh up fake`
# is recreated by the stack's owner when the code it serves (ci/fake) changed. Two users start at once: A sets its scenario and holds the fake for 4 s; B starts 1 s later, changes ci/fake in a copy of the tree and so makes the owner recreate the fake, and sets its own scenario. Each must find its own
# scenario and its own request in the record at the end (before the lock, A found B's scenario and an empty record: the M0.6 flake of slice-end #4, review point ii).
set -uo pipefail; cd "$(dirname "$0")/../.."; . ci/lib.sh
ci/stack need fake >/dev/null 2>&1
T=$(mktemp -d); mkdir -p $T/src/ci; cp -r ci/fake $T/src/ci/fake; echo '# P0-shared: an input that changed' >> $T/src/ci/fake/fake_provider.py; export RECREATE_SRC=$T/src
ci/harness-proof/shared-user.sh A 4 > $T/A 2>&1 &
sleep 1
ci/harness-proof/shared-user.sh B 1 recreate > $T/B 2>&1 &
wait
sed 's/^/   /' $T/A $T/B
grep -q '^A ok' $T/A && pass "user A found its own scenario and its own record after user B ran" || fail "user A was clobbered by user B"
grep -q '^B ok' $T/B && pass "user B found its own scenario and its own record" || fail "user B was clobbered"
a_end=$(awk '$2=="end"{print $3}' $T/A)
b_start=$(awk '$2=="start"{l=$3} END{print l}' $T/B)   # B's script waits for the lock inside lib.sh's re-exec: its LAST start line is the one after the lock
awk -v a="$a_end" -v b="$b_start" 'BEGIN{exit !(b>=a)}' && pass "B started its work only after A had finished (one user of the fake at a time)" || fail "B started at $b_start, before A ended at $a_end"
ci/stack up fake >/dev/null 2>&1 && pass "the fake is back on this tree's own code (the owner recreated it once more)" || fail "the fake could not be put back"
rm -rf $T
finish
